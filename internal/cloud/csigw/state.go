package csigw

// state.go says whether clusters get block volumes and, when they do not, why: one code and one operator text for
// every surface (the Check, the provider pages, the API, the enable action), so none of them words it its own way.

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// Codes of a State. "" is the good one; CodeSharedWorkers and CodeNotCalled leave block volumes available.
const (
	CodeOK                 = ""
	CodeGatewayOff         = "gateway_off"
	CodeGatewayCertificate = "gateway_certificate"
	CodeNoToken            = "no_token"
	CodeTokenRefused       = "token_refused"
	CodeRightsMissing      = "rights_missing"
	CodeUnknown            = "unknown"
	CodeChartTooOld        = "chart_too_old"
	CodeClassNames         = "class_names"
	CodeSharedWorkers      = "shared_workers"
	CodeNotCalled          = "not_called"
)

// State is what the portal says about block volumes on one compute provider: a code of the list above and the
// operator's text for it.
type State struct {
	Code    string
	Message string
}

// Available: new clusters get StorageClasses.
func (s State) Available() bool {
	return s.Code == CodeOK || s.Code == CodeSharedWorkers || s.Code == CodeNotCalled
}

// words fills the operator texts; a text uses what it needs.
type words struct {
	url, provider, tokenID, detail, chart, cluster string
	classes, unnamed                               []string
}

func say(code string, w words) State {
	var m string
	switch code {
	case CodeGatewayOff:
		m = "The portal's gateway listener is off, so clusters get no block volumes. Turn it on at an address of the portal that the platform's nodes reach: " +
			"with Docker Compose run ./proxcloud-up.sh install --cluster-gateway <address> on the portal's host; " +
			"with Helm set api.csiGateway.enabled to true, api.csiGateway.service.loadBalancerIP to a free address of your load balancer and " +
			"api.csiGateway.allowedCIDRs to the addresses of those nodes (needs cert-manager)."
	case CodeGatewayCertificate:
		host := w.url
		if u, err := url.Parse(w.url); err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
		m = "The gateway listener's certificate is not for " + host + ", the host of its URL, so no cluster can trust it. " +
			"Restart the API if it makes its own certificate. Otherwise issue one for that host: with Helm cert-manager does it within minutes of a new URL, " +
			"and the API reads the new file without a restart."
	case CodeNoToken:
		m = "The gateway listener is on at " + w.url + ". The Proxmox provider " + w.provider +
			" has no gateway token yet: press Turn on block volumes on that provider's page."
	case CodeTokenRefused:
		m = "Proxmox does not accept the gateway token " + w.tokenID + " of " + w.provider +
			": it was deleted or its secret changed. Press Check and repair on that provider's page."
	case CodeRightsMissing:
		m = "The gateway token " + w.tokenID + " lacks " + w.detail + ". Press Check and repair on the provider's page."
	case CodeUnknown:
		m = "Proxmox did not answer, so the gateway token could not be checked: " + w.detail
	case CodeChartTooOld:
		m = "The Kubernetes provider pins cluster chart " + w.chart + "; block volumes need " + kamaji.GatewayChartVersion + " or later."
	case CodeClassNames:
		m = "No storage profile of " + w.provider + " can be a StorageClass"
		if len(w.unnamed) == 0 { // such a provider refuses every cluster create too
			m += ": none holds boot disks"
		}
		m += "." + unnamed(w.unnamed)
	case CodeSharedWorkers:
		m = "This Kubernetes provider runs shared workers: its clusters use the operator's own proxmox-csi token, not the gateway."
	case CodeNotCalled:
		m = "The controller of cluster " + w.cluster + " has not called the gateway for 15 minutes or more since it was set up: the platform's nodes may not reach " + w.url + "."
	case CodeOK:
		m = fmt.Sprintf("Block volumes are on: one StorageClass per storage profile that holds boot disks (%s). Default: %s.", strings.Join(w.classes, ", "), w.classes[0]) + unnamed(w.unnamed)
	}
	return State{code, m}
}

// unnamed is the sentence about the profiles whose slug is no name for a StorageClass, "" when there is none.
func unnamed(slugs []string) string {
	if len(slugs) == 0 {
		return ""
	}
	return " Left out: " + strings.Join(slugs, ", ") + ". The name of a StorageClass has only lowercase letters, digits, - and .: add a profile with such an id for the same store."
}

// classNames are the profiles of a compute provider that a cluster is offered as StorageClasses, the default first, and
// the ones it is not because of their slug.
func classNames(compute *externalservice.ExternalService) (names, unnamed []string) {
	for _, p := range compute.PVEBlockProfiles() {
		if kamaji.ValidClassName(p.Slug) {
			names = append(names, p.Slug)
		} else {
			unnamed = append(unnamed, p.Slug)
		}
	}
	return names, unnamed
}

// Off is what the settings alone say, with no call to Proxmox: CodeOK when nothing in them keeps a cluster of a
// Kubernetes provider on cluster chart chart (shared: it runs shared workers), with its workers on compute, from block
// volumes. An empty chart skips the chart's check. Its text for CodeOK is empty: the token was not tried.
func (e Endpoint) Off(chart string, shared bool, compute *externalservice.ExternalService) State {
	w := words{url: e.URL, provider: compute.Name, chart: chart}
	w.classes, w.unnamed = classNames(compute)
	switch _, token := compute.PVECSIGatewayConfig(); {
	case shared:
		return say(CodeSharedWorkers, w)
	case e.URL == "":
		return say(CodeGatewayOff, w)
	case !CertificateCovers(e.CertFile, e.URL):
		return say(CodeGatewayCertificate, w)
	case !token:
		return say(CodeNoToken, w)
	case chart != "" && !kamaji.ChartHasGatewayCSI(chart):
		return say(CodeChartTooOld, w)
	case len(w.classes) == 0:
		return say(CodeClassNames, w)
	}
	return State{}
}

// silentAfter is how long a cluster's controller may keep quiet before State names it. The controller asks for the
// stores' free space about once a minute, so a working one is never silent this long.
const silentAfter = 15 * time.Minute

// State is Off, then what Proxmox says of the gateway's token, then whether the clusters' controllers call.
func (t *Tokens) State(ctx context.Context, es *externalservice.ExternalService, chart string, shared bool) State {
	if s := t.Endpoint.Off(chart, shared, es); s.Code != CodeOK {
		return s
	}
	cfg, _ := es.PVECSIGatewayConfig()
	w := words{url: t.Endpoint.URL, provider: es.Name, tokenID: cfg.TokenID}
	unknown := func(err error) State { w.detail = err.Error(); return say(CodeUnknown, w) }
	creds, err := t.Reg.liveCredentials(ctx, es.ID)
	if err != nil {
		return unknown(err)
	}
	pools, stores, err := t.scope(ctx, es, creds)
	if err != nil {
		return unknown(err)
	}
	gw, err := pve.New(cfg)
	if err != nil {
		return unknown(err)
	}
	missing, err := gw.GatewayLacks(ctx, pve.CSIGatewayPrivileges(pools, stores))
	switch {
	case pve.IsUnauthorized(err):
		return say(CodeTokenRefused, w)
	case err != nil:
		return unknown(err)
	case len(missing) > 0:
		for i, m := range missing {
			if i > 0 {
				w.detail += "; "
			}
			w.detail += m.String()
		}
		return say(CodeRightsMissing, w)
	}
	for _, c := range creds {
		if c.silent(t.Started, time.Now()) {
			w.cluster = c.ID
			return say(CodeNotCalled, w)
		}
	}
	w.classes, w.unnamed = classNames(es)
	return say(CodeOK, w)
}

// silent: the last call, or where there is none the credential's creation, is silentAfter ago. Nothing before since
// (the API's start) counts: calls were not recorded before the release that brought LastSeenAt, and none arrive while
// the API is down.
func (c *Credential) silent(since, now time.Time) bool {
	for _, at := range []*time.Time{c.CreatedAt, c.LastSeenAt} {
		if at != nil && at.After(since) {
			since = *at
		}
	}
	return now.Sub(since) >= silentAfter
}

// liveCredentials are the credentials of the clusters on a compute provider that are not revoked, by cluster id.
func (s *Store) liveCredentials(ctx context.Context, serviceID string) ([]Credential, error) {
	var rows []Credential
	if err := s.creds.Find(ctx, pgdoc.M{"computeServiceId": serviceID}, &rows); err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(c Credential) bool { return c.RevokedAt != nil })
	slices.SortFunc(rows, func(a, b Credential) int { return strings.Compare(a.ID, b.ID) })
	return rows, nil
}

// liveStorages are the stores that hold a disk of any cluster on a compute provider, also of one being released.
func (s *Store) liveStorages(ctx context.Context, serviceID string) ([]string, error) {
	return s.vols.Distinct(ctx, "storage", pgdoc.M{"computeServiceId": serviceID, "state": pgdoc.M{"$ne": StateDeleted}})
}
