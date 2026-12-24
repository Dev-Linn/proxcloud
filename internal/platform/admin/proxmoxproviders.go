package admin

// proxmoxproviders.go: what a save of a Proxmox provider is held to when the portal has another one. One provider is one
// cluster and one region whose key is set once, and no two clusters may use the same public addresses or tenant range
// (externalservice/clusters.go). A question that only the operator can answer is a 409 with details.reason; the answer
// is a field of the same save, and it is in the audit log. On a site with one Proxmox provider only the region is
// checked, and no save asks a cluster anything.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// The operator's answers, fields of the body beside config. They are never stored.
const (
	answerOverlap          = "acknowledgeOverlap" // these clusters share no switch and no route reflector
	answerDifferentCluster = "differentCluster"   // the same node names and addresses, but another site
)

var answerKeys = []string{answerOverlap, answerDifferentCluster}

type providerAnswers struct{ overlap, differentCluster bool }

// takeAnswers takes the answers out of a provider document.
func takeAnswers(doc pgdoc.M) providerAnswers {
	a := providerAnswers{overlap: doc[answerOverlap] == true, differentCluster: doc[answerDifferentCluster] == true}
	for _, k := range answerKeys {
		delete(doc, k)
	}
	return a
}

func question(reason, msg string) *httpx.HTTPError {
	return httpx.NewError(http.StatusConflict, http.StatusConflict, msg).WithDetails(map[string]any{"reason": reason})
}

// locationErr refuses a config.proxmoxServiceId (the location of a database provider, an object store or a file server)
// that names no Proxmox provider.
func (h *Handler) locationErr(ctx context.Context, cfg map[string]any) *httpx.HTTPError {
	v, ok := cfg[externalservice.ProxmoxServiceIDKey]
	if !ok || v == nil || v == "" || h.esSvc == nil {
		return nil
	}
	id, _ := v.(string)
	if es, err := h.esSvc.Get(ctx, id); err != nil || !es.IsProxmox() {
		return httpx.BadRequest(fmt.Sprintf("config.%s must be the id of a Proxmox provider, not %v", externalservice.ProxmoxServiceIDKey, v))
	}
	return nil
}

func (h *Handler) otherProxmox(ctx context.Context, id string) ([]externalservice.ExternalService, error) {
	all, err := h.esSvc.ListByType(ctx, externalservice.TypeCloud)
	return slices.DeleteFunc(all, func(e externalservice.ExternalService) bool { return !e.IsProxmox() || e.ID == id }), err
}

// peersOf are the providers as a network config is compared with them, with the public addresses their servers have.
func (h *Handler) peersOf(ctx context.Context, others []externalservice.ExternalService) ([]externalservice.PVEPeer, error) {
	ips := project.NewPublicIPRepo(h.repo.db)
	out := make([]externalservice.PVEPeer, len(others))
	for i := range others {
		rows, err := ips.PublicOfService(ctx, others[i].ID)
		if err != nil {
			return nil, err
		}
		out[i] = externalservice.PVEPeer{Name: others[i].Name, Network: others[i].PVENetworkConfig()}
		for _, row := range rows {
			out[i].Held = append(out[i].Held, row.IP)
		}
	}
	return out, nil
}

// compared runs a save of a Proxmox provider, a save of a Kubernetes provider or a delete under the lock of all of them
// (externalservice.PVEProvidersLock). Its tables are made before: in a
// transaction a missing one is an error, not an empty one.
func (h *Handler) compared(ctx context.Context, save func(context.Context) error) error {
	for _, c := range []string{externalServiceCollection, "pvePublicIp", "auditEvent"} {
		if err := h.repo.db.C(c).Ensure(ctx); err != nil {
			return err
		}
	}
	return h.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := h.repo.db.LockXact(ctx, externalservice.PVEProvidersLock); err != nil {
			return err
		}
		return save(ctx)
	})
}

// sameAsAsked refuses a save when what the clusters answered before the lock may no longer hold: a provider was added
// since, or its addresses lead elsewhere now.
func sameAsAsked(asked, now []externalservice.ExternalService) error {
	for i := range now {
		what := ""
		k := slices.IndexFunc(asked, func(o externalservice.ExternalService) bool { return o.ID == now[i].ID })
		if k < 0 {
			what = "added"
		} else if !slices.Equal(asked[k].PVEConfig().Endpoints(), now[i].PVEConfig().Endpoints()) {
			what = "changed"
		}
		if what != "" {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("The Proxmox provider %q was %s at the same time. Try again", now[i].Name, what))
		}
	}
	return nil
}

// newProxmox checks a Proxmox provider that is about to be stored and returns how to store it: under the lock of all such
// writes, checked again against the providers there are by then. doc still has its secret in the clear.
func (h *Handler) newProxmox(ctx context.Context, doc pgdoc.M, a providerAnswers, insert func(context.Context) error) (func(context.Context) error, *httpx.HTTPError) {
	es := &externalservice.ExternalService{Config: ensureConfig(doc), Secret: doc["secret"]}
	rules := func(ctx context.Context, others []externalservice.ExternalService) (asked []string, err error) {
		if err := es.SetNewPVERegion(others, h.defaultRegion); err != nil {
			return nil, httpx.BadRequest(err.Error())
		}
		peers, err := h.peersOf(ctx, others)
		if err != nil {
			return nil, err
		}
		return overlapErr(es.PVENetworkConfig(), nil, peers, a)
	}
	others, err := h.otherProxmox(ctx, "")
	if err == nil {
		_, err = rules(ctx, others)
	}
	if err != nil {
		return nil, answerOf(err)
	}
	if len(others) > 0 && !a.differentCluster {
		found := compareClusters(ctx, es.PVEConfig(), nil, others)
		if found.mixed != "" {
			return nil, httpx.BadRequest(found.mixed)
		}
		if len(found.same) > 0 {
			return nil, question("same_cluster", sameCluster(found.same[0].Name)+". One provider is one cluster: nodes that join it need no provider of their own. "+
				"If this is another cluster whose nodes only have the same names and addresses, send the same save with "+answerDifferentCluster+": true")
		}
		if len(found.unread) > 0 {
			return nil, question("same_cluster", "Could not check whether this cluster is registered already: "+strings.Join(found.unread, "; ")+
				". Try again when it answers, or, if you are sure that it is another cluster, send the same save with "+answerDifferentCluster+": true")
		}
	}
	return func(ctx context.Context) error {
		return h.compared(ctx, func(ctx context.Context) error {
			now, err := h.otherProxmox(ctx, "")
			if err != nil {
				return err
			}
			if err := sameAsAsked(others, now); err != nil {
				return err
			}
			asked, err := rules(ctx, now)
			if err != nil {
				return err
			}
			if len(now) > 0 {
				// Projects come to a further cluster by the operator's hand: a create that says nothing does not open it.
				if es.Config[externalservice.AttachPolicyKey] == nil {
					es.Config[externalservice.AttachPolicyKey] = false
				}
				// The last moment at which a row that names no location can only mean the one there is, but for a Kubernetes
				// provider that holds an address of the new one.
				es.ID, es.Status = str(doc["_id"]), str(doc["status"])
				var log externalservice.AuditLog
				if h.audit != nil {
					log = h.audit.Log
				}
				if _, _, err = h.esSvc.FillLocations(ctx, h.defaultRegion, es, log); err != nil {
					return err
				}
			}
			if err := insert(ctx); err != nil {
				return err
			}
			return h.logAnswers(ctx, doc, asked, len(now) > 0 && a.differentCluster)
		})
	}, nil
}

// answerOf is err as the answer of a check.
func answerOf(err error) *httpx.HTTPError {
	var herr *httpx.HTTPError
	if errors.As(err, &herr) {
		return herr
	}
	return httpx.NewError(http.StatusInternalServerError, http.StatusInternalServerError, "The providers cannot be read").WithCause(err)
}

// changedProxmox checks a save of a stored Proxmox provider in the same way; was is the row as the save read it. An API
// address it did not have must not lead to the cluster of another provider, if there is one. An address that cannot be
// read does not stop the save, as it may be the repair of an address after a node was lost. Nor does a cluster that was
// registered twice before there was a check: the row stays on the cluster it is on.
func (h *Handler) changedProxmox(ctx context.Context, id string, doc pgdoc.M, a providerAnswers, was providerRead, save func(context.Context) error) (func(context.Context) error, *httpx.HTTPError) {
	es := h.esSvc.Decrypt(&externalservice.ExternalService{Config: ensureConfig(doc), Secret: doc["secret"]})
	added := slices.ContainsFunc(es.PVEConfig().Endpoints(), func(u string) bool { return !slices.Contains(was.endpoints, u) })
	var compared []externalservice.ExternalService // the providers whose nodes were asked for
	if added && !a.differentCluster {
		others, err := h.otherProxmox(ctx, id)
		if err != nil {
			return nil, answerOf(err)
		}
		compared = others
	}
	if len(compared) > 0 { // the only provider is compared with nothing, as at its create
		found := compareClusters(ctx, es.PVEConfig(), was.endpoints, compared)
		if found.mixed != "" {
			return nil, httpx.BadRequest(found.mixed)
		}
		if len(found.same) > 0 {
			stored, err := h.esSvc.Get(ctx, id)
			if err != nil {
				return nil, answerOf(err)
			}
			before, unread := stored.PVEConfig(), ""
			before.APIURL, before.APIURLs = "", was.endpoints
			nodes := membersOf(ctx, before)[0]
			if nodes.err != nil {
				unread = ". If it was registered twice before, this provider is on that cluster already, but its stored addresses do not answer (" + nodes.err.Error() + "), so that cannot be told: then send it too"
			}
			for _, same := range found.same {
				if nodes.err == nil && shareNode(nodes.ips, same.ips) {
					continue
				}
				return nil, question("same_cluster", sameCluster(same.Name)+". If these addresses lead to another cluster whose nodes only have the same names and addresses, send the same save with "+
					answerDifferentCluster+": true"+unread)
			}
		}
	}
	return func(ctx context.Context) error {
		return h.compared(ctx, func(ctx context.Context) error {
			stored, err := h.esSvc.Get(ctx, id)
			if errors.Is(err, externalservice.ErrNotFound) {
				return serviceNotFoundErr(id)
			}
			if err != nil {
				return err
			}
			// The save carries the addresses it read, and they were compared with the others then, not now.
			if !slices.Equal(stored.PVEConfig().Endpoints(), was.endpoints) {
				return httpx.NewError(http.StatusConflict, http.StatusConflict, "The addresses of this provider were changed at the same time. Try again")
			}
			next := &externalservice.ExternalService{Config: ensureConfig(doc)}
			// An old provider without a region whose resources carry one: it was the default region of its time, and
			// writing it down is no change (FillRegions leaves it to the operator).
			if raw, _ := stored.Config["region"].(string); strings.TrimSpace(raw) == "" {
				used, err := h.esSvc.RegionsInUse(ctx, id)
				if err != nil {
					return err
				}
				if r := next.PVERegionInEffect(h.defaultRegion); slices.Contains(used, r) {
					stored.Config["region"] = r
				}
			}
			if err := externalservice.PVERegionChange(stored, next, h.defaultRegion); err != nil {
				return question("region", err.Error())
			}
			others, err := h.otherProxmox(ctx, id)
			if err != nil {
				return err
			}
			if added && !a.differentCluster {
				if err := sameAsAsked(compared, others); err != nil {
					return err
				}
			}
			peers, err := h.peersOf(ctx, others)
			if err != nil {
				return err
			}
			old := stored.PVENetworkConfig()
			asked, err := overlapErr(next.PVENetworkConfig(), &old, peers, a)
			if err != nil {
				return err
			}
			if err := save(ctx); err != nil {
				return err
			}
			return h.logAnswers(ctx, doc, asked, added && len(others) > 0 && a.differentCluster)
		})
	}, nil
}

// overlapErr is the refusal of a network config that takes what another cluster has, or the question about it. asked is
// what the operator has answered for.
func overlapErr(next externalservice.PVENetwork, stored *externalservice.PVENetwork, others []externalservice.PVEPeer, a providerAnswers) (asked []string, err error) {
	refused, asked := externalservice.PVENetworkOverlaps(next, stored, others)
	if len(refused) > 0 {
		return nil, httpx.BadRequest(strings.Join(refused, ". "))
	}
	if len(asked) > 0 && !a.overlap {
		return nil, question("overlap", strings.Join(asked, ". ")+
			". Give this cluster numbers of its own, or, if the clusters share no switch and no route reflector, send the same save with "+answerOverlap+": true")
	}
	return asked, nil
}

func sameCluster(name string) string {
	return fmt.Sprintf("This cluster is already registered as %q", name)
}

// membersTimeout bounds one read of a cluster, of its nodes or its controllers. A connection to a dead address takes 5
// seconds of it.
const membersTimeout = 20 * time.Second

// members are the nodes of one cluster, by name, with their addresses.
type members struct {
	ips map[string]string
	err error
}

// membersOf reads the nodes behind each connection, all at once.
func membersOf(ctx context.Context, cfgs ...pve.Config) []members {
	out := make([]members, len(cfgs))
	var wg sync.WaitGroup
	for i, cfg := range cfgs {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, membersTimeout)
			defer cancel()
			c, err := pve.New(cfg)
			if err == nil {
				out[i].ips, err = c.Members(ctx)
			}
			out[i].err = err
		})
	}
	wg.Wait()
	return out
}

// shareNode: a node of one name and address is in both, so they are one cluster.
func shareNode(a, b map[string]string) bool {
	for node, ip := range a {
		if ip != "" && b[node] == ip {
			return true
		}
	}
	return false
}

// apart: the two are certainly two clusters. A node of one name whose address one of them does not know proves nothing.
func apart(a, b map[string]string) bool {
	for node, ip := range a {
		if other, both := b[node]; both && (ip == "" || other == "" || ip == other) {
			return false
		}
	}
	return true
}

// sameProvider is another provider that is on the cluster asked about, with the nodes it answered.
type sameProvider struct {
	Name string
	ips  map[string]string
}

// clusterCheck is what compareClusters found.
type clusterCheck struct {
	same   []sameProvider
	mixed  string   // the refusal of addresses that lead to two clusters
	unread []string // the clusters and addresses that did not answer, and why
}

// compareClusters looks for the providers among others that are the cluster behind cfg: they have a node in common, by
// name and address. Every address of cfg that is not in known is read by itself. A client takes the first address that
// answers, so a wrong one behind a good one would show only once the good one is down. The known ones are read as one
// connection: the new ones must lead to the cluster they lead to.
func compareClusters(ctx context.Context, cfg pve.Config, known []string, others []externalservice.ExternalService) (found clusterCheck) {
	only := func(urls ...string) pve.Config {
		c := cfg
		c.APIURL, c.APIURLs = "", urls
		return c
	}
	var asked []pve.Config
	var names []string
	var kept []string
	for _, u := range cfg.Endpoints() {
		if slices.Contains(known, u) {
			kept = append(kept, u)
		} else {
			asked, names = append(asked, only(u)), append(names, u)
		}
	}
	if len(kept) > 0 {
		asked, names = append([]pve.Config{only(kept...)}, asked...), append([]string{kept[0]}, names...)
	}
	own := len(asked)
	for i := range others {
		asked = append(asked, others[i].PVEConfig())
	}
	answers := membersOf(ctx, asked...)
	first := -1
	for i, m := range answers[:own] {
		name := strings.TrimSuffix(names[i], "/api2/json")
		switch {
		case m.err != nil:
			found.unread = append(found.unread, fmt.Sprintf("this cluster at %s: %v", name, m.err))
		case first < 0:
			first = i
		case apart(answers[first].ips, m.ips):
			found.mixed = fmt.Sprintf("%s and %s lead to two clusters: apiUrl and apiUrls are addresses of one", strings.TrimSuffix(names[first], "/api2/json"), name)
		}
	}
	for i := range others {
		m := answers[own+i]
		if m.err != nil {
			found.unread = append(found.unread, fmt.Sprintf("%q: %v", others[i].Name, m.err))
			continue
		}
		if slices.ContainsFunc(answers[:own], func(o members) bool { return shareNode(o.ips, m.ips) }) {
			found.same = append(found.same, sameProvider{others[i].Name, m.ips})
		}
	}
	return found
}

// logAnswers writes the audit events of the operator's answers in the transaction of the save.
func (h *Handler) logAnswers(ctx context.Context, doc pgdoc.M, overlaps []string, differentCluster bool) error {
	if len(overlaps) > 0 {
		if err := h.logAnswer(ctx, doc, answerOverlap, overlaps); err != nil {
			return err
		}
	}
	if differentCluster {
		return h.logAnswer(ctx, doc, answerDifferentCluster, nil)
	}
	return nil
}

func (h *Handler) logAnswer(ctx context.Context, doc pgdoc.M, answer string, about []string) error {
	if h.audit == nil {
		return nil
	}
	actor := ""
	if rc := httpx.RC(ctx); rc != nil {
		if actor = rc.Sub; actor == "" {
			actor = rc.SigV4KeyID
		}
	}
	ev := audit.AdminEvent(actor, actor)
	ev.EventContext, ev.Action, ev.Outcome = audit.ContextPlatform, audit.ActionUpdate, audit.OutcomeSuccess
	ev.ResourceType, ev.ResourceMetadata = "EXTERNAL_SERVICE", map[string]any{"operation": answer}
	ev.ResourceID, _ = doc["_id"].(string)
	ev.ResourceDisplayName, _ = doc["name"].(string)
	if len(about) > 0 {
		ev.ResourceMetadata["about"] = about
	}
	return h.audit.Log(ctx, ev)
}

// liveNetwork is the network config of a Proxmox provider with the ASNs its EVPN controllers have in Proxmox, and what
// differs from the config. Without an EVPN zone nothing is asked. unread is why the controllers could not be read; the
// config then counts.
func liveNetwork(ctx context.Context, cfg pve.Config, n externalservice.PVENetwork) (live externalservice.PVENetwork, differs []string, unread error) {
	evpn := false
	for _, z := range n.Zones {
		evpn = evpn || z.Type() == "evpn"
	}
	if !evpn {
		return n, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, membersTimeout)
	defer cancel()
	c, err := pve.New(cfg)
	if err != nil {
		return n, nil, err
	}
	controllers, err := c.ListSDNControllers(ctx)
	if err != nil {
		return n, nil, err
	}
	live, differs = n.WithLiveASNs(controllers)
	return live, differs, nil
}

// otherClustersCheck is the row of the connection test that compares the provider with the other Proxmox providers; no
// row without one. What a save would refuse or ask is a warning here, for the sites that had it before there was a check.
// The ASNs are those the controllers of every cluster really have. es is nil for a connection that is not stored yet:
// then only the cluster itself is compared.
func (h *Handler) otherClustersCheck(ctx context.Context, cfg pve.Config, es *externalservice.ExternalService) []PVECheck {
	if h.esSvc == nil {
		return nil
	}
	id := ""
	if es != nil {
		id = es.ID
	}
	others, err := h.otherProxmox(ctx, id)
	if err != nil || len(others) == 0 {
		return nil
	}
	var (
		wg      sync.WaitGroup
		peers   []externalservice.PVEPeer
		network externalservice.PVENetwork
		found   []string
		differs []string
		noASN   = make([]error, len(others)+1) // the last one is this cluster's
	)
	if es != nil {
		if peers, err = h.peersOf(ctx, others); err != nil {
			return []PVECheck{{ID: "other-clusters", Status: checkWarn, Message: "The addresses in use on the other Proxmox providers could not be read, so nothing was compared."}}
		}
		wg.Go(func() { network, differs, noASN[len(others)] = liveNetwork(ctx, cfg, es.PVENetworkConfig()) })
		for i := range peers {
			wg.Go(func() { peers[i].Network, _, noASN[i] = liveNetwork(ctx, others[i].PVEConfig(), peers[i].Network) })
		}
	}
	clusters := compareClusters(ctx, cfg, nil, others)
	wg.Wait()
	for _, same := range clusters.same {
		found = append(found, sameCluster(same.Name)+".")
	}
	if clusters.mixed != "" {
		found = append(found, clusters.mixed+".")
	}
	for _, u := range clusters.unread {
		found = append(found, "Not compared, because it did not answer: "+u+".")
	}
	if es != nil {
		region := es.PVERegionInEffect(h.defaultRegion)
		for i := range others {
			if others[i].PVERegionInEffect(h.defaultRegion) == region {
				found = append(found, fmt.Sprintf("The provider %q has the region %q too. It cannot change; give each a display name (config.regions.%s.displayName) so that customers can tell them apart.", others[i].Name, region, region))
			}
		}
		if names := es.RegionNames(); len(names) > 1 {
			found = append(found, "It has several regions ("+strings.Join(names, ", ")+"), and customers see each as a location of its own. One Proxmox cluster is one region: keep "+region+" in config.regions.")
		}
		found = append(found, differs...)
		for i, err := range noASN {
			if err != nil {
				whose := "this provider"
				if i < len(others) {
					whose = fmt.Sprintf("the provider %q", others[i].Name)
				}
				found = append(found, fmt.Sprintf("The EVPN controllers of %s could not be read (%v): the ASN in its config was compared, not the one it has.", whose, err))
			}
		}
		refused, asked := externalservice.PVENetworkOverlaps(network, nil, peers)
		for _, o := range append(refused, asked...) {
			found = append(found, strings.ToUpper(o[:1])+o[1:]+".")
		}
	}
	if len(found) > 0 {
		return []PVECheck{{ID: "other-clusters", Status: checkWarn, Message: strings.Join(found, "\n")}}
	}
	return []PVECheck{{ID: "other-clusters", Status: checkOK, Message: "It shares no node, region, address range, VLAN tag or ASN with the other Proxmox providers."}}
}
