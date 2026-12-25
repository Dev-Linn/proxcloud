package admin

// pveadmin.go — Proxmox provider admin surface: the connection test.
// POST /api/v1/admin/service/proxmox/auth: authenticate with
// creds from the body — or the stored service via ?externalServiceId, so the FE
// re-tests without resending the token secret — and return what the token can see
// (nodes, storages, SDN zones, PCI mappings) to populate the provider form and
// drive the GPU/SDN preflight badges. Fails while the datacenter firewall is off,
// a node runs the iptables (not nftables) firewall, or a stored provider's public
// network sits on a node's management bridge.
// Missing ProxCloudPlatform privileges come back as warnings, not failures.
// ?checks=all answers 200 with one row per check instead of stopping at the first failure.
//
// Storage capabilities: POST /service/{id}/storage/detect re-detects, persists
// config.capabilities and proposes storage profiles; PUT /service/{id}/storage-classes sets the per-storage class overrides;
// a storageProfiles save is validated against a fresh detection (validatePVEStorageProfiles).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// pveAuthReq is the connection-test request body. All fields optional when
// ?externalServiceId resolves a stored provider. A field the body leaves out is nil, so that with
// a stored provider and a blank secret only the fields it does carry replace the stored ones.
type pveAuthReq struct {
	APIURL      *string  `json:"apiUrl"`
	APIURLs     []string `json:"apiUrls"`
	CACert      *string  `json:"caCert"`
	TokenID     *string  `json:"tokenId"`
	TokenSecret string   `json:"tokenSecret"`
	Fingerprint *string  `json:"fingerprint"`
	InsecureTLS *bool    `json:"insecureTls"`
}

// PVECheck is one row of the connection test, returned with ?checks=all. The ids are part of the API (docs/api.md).
type PVECheck struct {
	ID      string `json:"id"`
	Status  string `json:"status"` // checkOK | checkWarn | checkFail
	Message string `json:"message"`
}

// checkWarn works but wants the operator's attention; checkFail does not work.
const (
	checkOK   = "ok"
	checkWarn = "warn"
	checkFail = "fail"
)

// PVEAuthResponse feeds the admin provider form.
type PVEAuthResponse struct {
	Version     string           `json:"version"`
	Nodes       []pve.Node       `json:"nodes"`
	Storages    []pve.StorageDef `json:"storages"`
	SDNZones    []pve.SDNZone    `json:"sdnZones"`
	PCIMappings []pve.PCIMapping `json:"pciMappings"`
	// Warnings are non-fatal findings, chiefly privileges the token lacks
	// against the ProxCloudPlatform role (docs/proxmox-permissions.md).
	Warnings []string `json:"warnings"`
	// Checks is every check that ran, one row each; only with ?checks=all.
	Checks []PVECheck `json:"checks,omitempty"`
	// Bridges and PresentedFingerprint come with ?checks=all, for callers who may change the provider only: both say
	// how the site is wired, and the fingerprint is there to be pinned. Bridges are the nodes' bridges, to choose a
	// public network from. PresentedFingerprint is the certificate of a connection that was refused over it.
	Bridges              []pve.NodeBridge `json:"bridges,omitempty"`
	PresentedFingerprint string           `json:"presentedFingerprint,omitempty"`
}

func (h *Handler) proxmoxAuth(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	var req pveAuthReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.WriteError(w, httpx.BadRequest("Invalid request body"))
		return
	}
	ctx := r.Context()
	var es *externalservice.ExternalService
	if id := r.URL.Query().Get("externalServiceId"); id != "" && h.esSvc != nil {
		if got, err := h.esSvc.Get(ctx, id); err == nil && got != nil && got.IsProxmox() {
			es = got
		}
	}
	_, granted, _ := h.adminContext(r)
	manage := rbac.Matches(granted, externalServiceManagePerm)
	cfg, ok := pveAuthConfig(req, es, manage)
	if !ok {
		httpx.WriteError(w, httpx.BadRequest("apiUrl, tokenId and tokenSecret are required"))
		return
	}
	all := r.URL.Query().Get("checks") == "all"
	out, herr := pveConnectionTest(ctx, cfg, es, all, manage)
	if herr == nil && out.Version != "" {
		for _, c := range h.otherClustersCheck(ctx, cfg, es) {
			if all {
				out.Checks = append(out.Checks, c)
			}
			if c.Status != checkOK {
				out.Warnings = append(out.Warnings, c.Message)
			}
		}
	}
	if ev, ok := pveAuthAuditEvent(r, req, es, cfg, herr); ok && h.audit != nil {
		h.logAuditNow(r, ev)
	}
	if herr != nil {
		httpx.WriteError(w, herr)
		return
	}
	httpx.OK(w, out)
}

// pveConnectionTest runs the connection test against cfg; es is the stored provider when the caller named one. It
// answers the first failed check as a 400, as it always has: installer stage 60 relies on that. With all it runs every
// check it still can and reports each one in Checks, so a cluster with its firewall off still gets its privilege gaps
// listed. Only a cluster that cannot be reached, or refuses the token, ends the list early. details adds the node
// bridges and the fingerprint of a refused certificate to that answer.
func pveConnectionTest(ctx context.Context, cfg pve.Config, es *externalservice.ExternalService, all, details bool) (PVEAuthResponse, *httpx.HTTPError) {
	out := PVEAuthResponse{Nodes: []pve.Node{}, Storages: []pve.StorageDef{}, SDNZones: []pve.SDNZone{}, PCIMappings: []pve.PCIMapping{}, Warnings: []string{}}
	add := func(id, status, msg string) {
		if all {
			out.Checks = append(out.Checks, PVECheck{ID: id, Status: status, Message: msg})
		}
	}
	// check records one check that fails the test: herr is its failure, nil when it passed. What it returns ends the test.
	check := func(id string, herr *httpx.HTTPError, passed string) *httpx.HTTPError {
		if herr == nil {
			add(id, checkOK, passed)
			return nil
		}
		add(id, checkFail, herr.Msg)
		if all {
			return nil
		}
		return herr
	}
	// warn records a check that only ever warns, with what it found, and returns that.
	warn := func(id, passed string, found []string) []string {
		if len(found) == 0 {
			add(id, checkOK, passed)
		} else {
			add(id, checkWarn, strings.Join(found, "\n"))
		}
		return found
	}
	cc, err := pve.New(cfg)
	if err != nil {
		return out, check("connect", httpx.BadRequest("Proxmox connection failed: "+err.Error()), "")
	}
	ver, err := cc.Version(ctx)
	if err != nil {
		// connection test → 400, not 500 (a bad credential is a client error)
		id := "connect"
		var ae *pve.APIError
		if errors.As(err, &ae) { // PVE answered: the address and its certificate are fine, the token is not
			add("connect", checkOK, "Proxmox answers at this address.")
			id = "token"
		} else if all && details {
			out.PresentedFingerprint = pve.PresentedFingerprint(err)
		}
		return out, check(id, httpx.BadRequest("Proxmox authentication failed: "+err.Error()), "")
	}
	out.Version, _ = ver["version"].(string)
	add("connect", checkOK, "Reached Proxmox VE "+out.Version+".")
	// Preflight: with the datacenter firewall off, security groups, VM anti-spoof
	// and the vnet tenant-isolation rules are all silently unenforced.
	if herr := check("firewall-datacenter", checkDatacenterFirewall(ctx, cc), "The datacenter firewall is on."); herr != nil {
		return out, herr
	}
	if herr := check("firewall-nodes", checkNodeFirewalls(ctx, cc), "Every online node runs the nftables firewall."); herr != nil {
		return out, herr
	}
	// Preflight: a stored provider's public networks must not sit on a node's
	// management bridge.
	if es != nil {
		if herr := check("public-networks", checkPublicNetworks(ctx, cc, es.PVENetworkConfig().PublicNetworks), "No public network is on a management bridge."); herr != nil {
			return out, herr
		}
	}
	for _, c := range tokenChecks(ctx, cc, cfg.TokenID) {
		add(c.ID, c.Status, c.Message)
		if c.Status != checkOK {
			out.Warnings = append(out.Warnings, c.Message)
		}
	}
	// Any provider: the volumes of tenant clusters carry the id too, with or without managed services. An id that
	// could not be read is a row only, not a warning of every test.
	if msg, free, known := cc.CSIVMIDCheck(ctx); free {
		add("csi-vmid", checkOK, msg)
	} else {
		add("csi-vmid", checkWarn, msg)
		if known {
			out.Warnings = append(out.Warnings, msg)
		}
	}
	var importFound []string // what is wrong with the import store; its row comes with the storage list below
	if es != nil {
		if es.PVEImportStorage() != "" {
			importFound = importStoreWarnings(ctx, cc, es.PVEImportStorage())
			out.Warnings = append(out.Warnings, importFound...)
		}
		out.Warnings = append(out.Warnings, warn("store-reach", "Tenant networks cannot reach the network stores.", storeReachWarnings(ctx, cc, es.PVENetworkConfig().BlockedCIDRs))...)
		out.Warnings = append(out.Warnings, warn("boot-iso", "The Kubernetes bootstrap ISO store is node-local and takes ISOs.", bootISOWarnings(ctx, cc, es.PVEBootISOStorage()))...)
		out.Warnings = append(out.Warnings, "Ordinary server seed CDs retain plaintext user-data. Check GET /admin/service/"+es.ID+"/seed-cleanup for pending cleanup; a separate complete global read-only inventory credential is required (docs/server-seed-safety.md).")
	}
	// Best-effort enrichment: a token narrow enough to miss one of these should not
	// fail the whole test — the form renders what it can.
	if ns, err := cc.Nodes(ctx); err == nil {
		out.Nodes = ns
	}
	ss, storageErr := cc.ListStorage(ctx)
	if storageErr == nil {
		out.Storages = ss
	}
	zs, zoneErr := cc.ListSDNZones(ctx)
	if zoneErr == nil {
		out.SDNZones = zs
	}
	ms, mappingErr := cc.ListPCIMappings(ctx)
	if mappingErr == nil {
		out.PCIMappings = ms
	}
	if es != nil && len(es.PVEGPUAliases()) > 0 {
		out.Warnings = append(out.Warnings, warn("gpu-mappings", "The token sees PCI mappings of config.gpus.", gpuMappingWarnings(es, ms, mappingErr))...)
	}
	if !all {
		return out, nil
	}
	// From here on: what only ?checks=all reports. None of it ever failed the connection test or was a warning of
	// it, and none may start to: these are rows, never a 400 and never in Warnings.
	out.Checks = append(out.Checks, versionCheck(out.Version), templatePoolCheck(ctx, cc))
	importStorage := ""
	if es != nil {
		netCfg := es.PVENetworkConfig()
		mgmt, complete, mgmtErr := cc.ManagementCIDRs(ctx)
		out.Checks = append(out.Checks, zoneCheck(netCfg, zs, zoneErr), cidrPoolCheck(netCfg.CIDRPool, mgmt, complete, mgmtErr), storageProfileCheck(es))
		if z, ok := netCfg.Zones[netCfg.DefaultZone]; netCfg.Isolation == pve.IsolationEVPN || (ok && z.Type() == "evpn") {
			out.Checks = append(out.Checks, frrCheck(ctx, cc))
		}
		out.Checks = append(out.Checks, tenantDNSCheck(ctx, cc, netCfg, mgmt, complete, mgmtErr)...)
		importStorage = es.PVEImportStorage()
	}
	if storageErr != nil {
		importFound = append(importFound, "Could not read the storages: "+storageErr.Error())
	} else {
		importFound = append(importFound, importContentProblems(ss, importStorage)...)
	}
	passed := "A storage takes import content."
	if importStorage != "" {
		passed = "Storage " + importStorage + " takes import content and the token can delete files there."
	}
	warn("import-store", passed, importFound)
	if details {
		out.Bridges, _ = cc.NodeBridges(ctx)
	}
	return out, nil
}

// minPVE is the oldest Proxmox VE the portal supports (docs/install.md).
var minPVE = [2]int{9, 2}

func versionCheck(version string) PVECheck {
	var major, minor int
	if n, _ := fmt.Sscanf(version, "%d.%d", &major, &minor); n == 0 {
		return PVECheck{ID: "version", Status: checkWarn, Message: fmt.Sprintf("Could not read the Proxmox VE version %q. ProxCloud needs %d.%d or later.", version, minPVE[0], minPVE[1])}
	}
	if major < minPVE[0] || (major == minPVE[0] && minor < minPVE[1]) {
		return PVECheck{ID: "version", Status: checkFail, Message: fmt.Sprintf("Proxmox VE %s found. ProxCloud needs %d.%d or later.", version, minPVE[0], minPVE[1])}
	}
	return PVECheck{ID: "version", Status: checkOK, Message: "Proxmox VE " + version + "."}
}

// templatePoolCheck: OS templates are read from pve.TemplatePool only, so without the pool the image list stays empty.
func templatePoolCheck(ctx context.Context, cc *pve.Client) PVECheck {
	pool, err := cc.GetPool(ctx, pve.TemplatePool)
	switch {
	case err != nil:
		return PVECheck{ID: "template-pool", Status: checkWarn, Message: "Could not read the pool " + pve.TemplatePool + ": " + err.Error()}
	case pool == nil:
		return PVECheck{ID: "template-pool", Status: checkWarn, Message: "The pool " + pve.TemplatePool + " does not exist yet. OS templates are read from it. The first template import creates it with the portal token (ProxCloudPlatform holds Pool.Allocate on /pool); for a token without Pool.Allocate on /pool, create it with `pveum pool add " + pve.TemplatePool + "`."}
	}
	return PVECheck{ID: "template-pool", Status: checkOK, Message: "The pool " + pve.TemplatePool + " exists."}
}

// zoneCheck: tenant networks need a default zone in the provider config. The zone itself is made with the first
// network, so it may be absent in Proxmox, but not be there as another type.
func zoneCheck(netCfg externalservice.PVENetwork, live []pve.SDNZone, liveErr error) PVECheck {
	z, ok := netCfg.Zones[netCfg.DefaultZone]
	if !ok {
		return PVECheck{ID: "zone", Status: checkFail, Message: "No tenant network zone is configured (config.network.defaultZone and zones). Network creates answer 503."}
	}
	if liveErr != nil {
		return PVECheck{ID: "zone", Status: checkWarn, Message: "Could not read the SDN zones: " + liveErr.Error()}
	}
	for _, l := range live {
		if l.Zone != z.Key {
			continue
		}
		if l.Type != z.Type() {
			return PVECheck{ID: "zone", Status: checkFail, Message: fmt.Sprintf("Zone %s exists in Proxmox as a %s zone, but is configured as %s.", z.Key, l.Type, z.Type())}
		}
		return PVECheck{ID: "zone", Status: checkOK, Message: fmt.Sprintf("Zone %s (%s) exists.", z.Key, l.Type)}
	}
	return PVECheck{ID: "zone", Status: checkOK, Message: fmt.Sprintf("Zone %s (%s) is created with the first tenant network.", z.Key, z.Type())}
}

// cidrPoolCheck: tenant CIDRs are carved from the pool. Inside a management network they would shadow the nodes.
// mgmt, complete and mgmtErr are what ManagementCIDRs answered.
func cidrPoolCheck(pool string, mgmt []string, complete bool, mgmtErr error) PVECheck {
	if pool == "" {
		return PVECheck{ID: "cidr-pool", Status: checkFail, Message: "No cidrPool is configured (config.network.cidrPool). Network creates answer 503."}
	}
	p, err := externalservice.ParseCIDRPool(pool)
	if err != nil {
		return PVECheck{ID: "cidr-pool", Status: checkFail, Message: err.Error() + "; it is " + pool + "."}
	}
	if mgmtErr != nil {
		return PVECheck{ID: "cidr-pool", Status: checkWarn, Message: "Could not read the node networks to compare cidrPool with them: " + mgmtErr.Error()}
	}
	for _, m := range mgmt {
		if mp, err := netip.ParsePrefix(m); err == nil && mp.Overlaps(p) {
			return PVECheck{ID: "cidr-pool", Status: checkWarn, Message: "cidrPool " + pool + " overlaps a management network of the nodes. Tenant networks carved there would shadow the nodes' own addresses: choose a range the site does not use."}
		}
	}
	if !complete { // a node that did not answer is left out of mgmt: not compared is not clear
		return PVECheck{ID: "cidr-pool", Status: checkWarn, Message: "Could not read the networks of every node; cidrPool " + pool + " was compared with the nodes that answered only."}
	}
	return PVECheck{ID: "cidr-pool", Status: checkOK, Message: "cidrPool " + pool + " is clear of the nodes' management networks."}
}

// storageProfileCheck: a server whose flavor names no profile is placed on the default one.
func storageProfileCheck(es *externalservice.ExternalService) PVECheck {
	def := es.PVEDefaultStorageProfile()
	if def == "" {
		return PVECheck{ID: "storage-profile", Status: checkFail, Message: "No default storage profile is configured (config.storageProfiles and defaultStorageProfile). Servers cannot be placed."}
	}
	if _, ok := es.PVEStorageProfiles()[def]; !ok {
		return PVECheck{ID: "storage-profile", Status: checkFail, Message: "defaultStorageProfile " + def + " is not one of the storage profiles."}
	}
	return PVECheck{ID: "storage-profile", Status: checkOK, Message: "The default storage profile is " + def + "."}
}

// frrCheck: an EVPN zone's FRR config is reloaded with frr-pythontools, which a stock node does not have.
func frrCheck(ctx context.Context, cc *pve.Client) PVECheck {
	missing, err := cc.NodesWithoutPackage(ctx, "frr-pythontools")
	switch {
	case err != nil:
		return PVECheck{ID: "frr", Status: checkWarn, Message: "Could not read the node packages to check for frr-pythontools, which EVPN zones need: " + err.Error()}
	case len(missing) > 0:
		return PVECheck{ID: "frr", Status: checkWarn, Message: "frr-pythontools is not installed on node " + strings.Join(missing, ", ") + ". EVPN zones need it: run `apt install frr-pythontools` there."}
	}
	return PVECheck{ID: "frr", Status: checkOK, Message: "frr-pythontools is installed on every online node."}
}

// tenantDNSCheck: on a network without DHCP a server, a load balancer's included, is given its node's DNS servers when
// neither it nor its OS template has a nameserver (pve.Client.GuestDNS). One in a network the isolation rules drop
// tenant traffic to answers none of them, and a loopback address, which Proxmox hands on as it is, makes the server ask
// itself. No row where networks have DHCP: servers there ask their gateway. Never a failure: whether names resolve also
// depends on the site's router and on those nameservers, which this does not read.
func tenantDNSCheck(ctx context.Context, cc *pve.Client, netCfg externalservice.PVENetwork, mgmt []string, complete bool, mgmtErr error) []PVECheck {
	zone, ok := netCfg.Zones[netCfg.DefaultZone]
	if !ok { // the row zone says so
		return nil
	}
	row := func(status string, lines ...string) []PVECheck {
		return []PVECheck{{ID: "tenant-dns", Status: status, Message: strings.Join(lines, "\n")}}
	}
	if netCfg.Isolation != pve.IsolationEVPN { // a zone per project is EVPN, which has no DHCP
		dhcp, err := (&pve.Service{C: cc}).ZoneDHCP(ctx, zone)
		if err != nil {
			return row(checkWarn, "Could not read the SDN zones to tell which DNS servers tenant servers get: "+err.Error())
		}
		if dhcp {
			return nil
		}
	}
	nodes, err := cc.Nodes(ctx)
	if err != nil {
		return row(checkWarn, "Could not read the nodes, whose DNS servers tenant servers can get: "+err.Error())
	}
	if mgmtErr != nil {
		return row(checkWarn, "Could not read the node networks to compare the nodes' DNS servers with them: "+mgmtErr.Error())
	}
	var found []string
	usedBy, repair := map[netip.Addr][]string{}, false
	for _, n := range nodes {
		if n.Status != "online" {
			continue
		}
		dns, err := cc.NodeDNS(ctx, n.Node)
		if err != nil {
			found = append(found, "Could not read the DNS servers of node "+n.Node+", which servers there can get: "+err.Error())
			continue
		}
		var loopback, others []string
		for _, d := range dns {
			switch a, err := netip.ParseAddr(d); {
			case err != nil || !a.Is4():
			case a.IsLoopback():
				loopback = append(loopback, d)
			default:
				others = append(others, d)
				usedBy[a] = append(usedBy[a], n.Node)
			}
		}
		switch {
		case len(loopback) > 0:
			repair = true
			line := "Node " + n.Node + " has the loopback DNS server " + strings.Join(loopback, ", ") + ". A tenant server or load balancer that is given it asks itself, not the node. "
			if len(others) > 0 {
				line += "Names can resolve there only through the node's other DNS servers: " + strings.Join(others, ", ") + "."
			} else {
				line += "The node has no other IPv4 DNS server to give."
			}
			found = append(found, line)
		case len(others) == 0:
			repair = true
			found = append(found, "Node "+n.Node+" has no IPv4 DNS server to give to tenant servers, whose networks are IPv4 only.")
		}
	}
	blocked := []struct {
		name string
		nets []netip.Prefix
	}{
		{"a management network of the nodes", prefixes(mgmt)},
		{"blockedCidrs", prefixes(netCfg.BlockedCIDRs)},
		{"sandboxCidrs", prefixes(netCfg.SandboxCIDRs)},
		{"cidrPool", prefixes([]string{netCfg.CIDRPool})},
	}
	var given []string
	for _, a := range slices.SortedFunc(maps.Keys(usedBy), netip.Addr.Compare) {
		slices.Sort(usedBy[a])
		who := a.String() + " (node " + strings.Join(slices.Compact(usedBy[a]), ", ") + ")"
		given = append(given, who)
		for _, b := range blocked {
			if i := slices.IndexFunc(b.nets, func(p netip.Prefix) bool { return p.Contains(a) }); i >= 0 {
				repair = true
				found = append(found, fmt.Sprintf("DNS server %s is inside %s (%s), which tenant networks may not reach. Tenant servers and load balancers on that node are given it unless they or their OS template set others, so names may not resolve there.", who, b.nets[i], b.name))
				break
			}
		}
	}
	if repair {
		found = append(found, "Set DNS servers that tenant networks reach. The public network must reach them too: a single load balancer asks from its public address. "+
			"Set them on the nodes (System > DNS) or on the OS templates (Cloud-Init > DNS servers). "+
			"On the templates they help new servers and load balancers only, and this warning then stays: it reads the nodes only. "+
			"Read docs/cloud-integration.md, \"DNS servers of customer servers\", first.")
	}
	if !complete {
		found = append(found, "Could not read the networks of every node; the DNS servers were compared with the networks of the nodes that answered only.")
	}
	if len(found) > 0 {
		return row(checkWarn, found...)
	}
	return row(checkOK, "Tenant servers on a network without DHCP, and load balancers, are given the DNS servers of their node unless they or their OS template set others: "+strings.Join(given, ", ")+
		". None of the nodes' is in a network that tenant networks may not reach. Whether they answer from there is not checked, and those set on a server or a template are not read.")
}

// importContentProblems: template import and customer image import write to a storage with import content, which no
// stock storage has. An ESXi host attached as a storage lists that content too, but it is read-only. importStorage is
// the provider's configured one ("" = none yet).
func importContentProblems(defs []pve.StorageDef, importStorage string) []string {
	takes := func(d pve.StorageDef) bool {
		return d.Disable != 1 && d.Type != pve.TypeESXi && slices.Contains(strings.Split(d.Content, ","), "import")
	}
	if importStorage == "" {
		if slices.ContainsFunc(defs, takes) {
			return nil
		}
		return []string{"No storage takes import content, which template import and customer image import need. Add it to a file storage: `pvesm set <storage> --content <its content>,import`."}
	}
	i := slices.IndexFunc(defs, func(d pve.StorageDef) bool { return d.Storage == importStorage })
	switch {
	case i < 0:
		return []string{"importStorage " + importStorage + " is not a storage of this cluster."}
	case defs[i].Type == pve.TypeESXi:
		return []string{"importStorage " + importStorage + " is an ESXi host: Proxmox reads VMs from it and cannot store a file there. Choose a file storage that takes import content (Platform setup, Storage)."}
	case !takes(defs[i]):
		return []string{"importStorage " + importStorage + " does not take import content: `pvesm set " + importStorage + " --content " + defs[i].Content + ",import`."}
	}
	return nil
}

// proxmoxSetupScript answers GET /admin/setup/proxmox-script as text: the script an operator runs as root on a node to
// create the portal token's identity (pve.PlatformSetupScript). Query: tokenId (default proxcloud@pve!platform), gpu
// (default false) and importStorage (default none); managedServices=true answers pve.ManagedSetupScript, with
// bootStorage (required) and isoStorage (default local). installation=<id> answers the root command of that
// managed-services installation instead (pve.EnrollScript): the stores are the installation's, tokenId defaults to
// its provider's, and the command marks the two platform tokens, stops on one it did not make and whose secret the
// portal does not hold, and hands the new secrets back in one PC-ENROLL line (PUT …/credentials with enroll); it goes
// without managedServices and the three storage parameters. installation=<id>&leg=<address or empty> answers the node leg
// command of that installation and nothing else (nodeLegScript). The portal holds no root credential and asks for none, so it
// cannot run this itself. A value that is not a plain id is a 400: the answer is run by a root shell.
func (h *Handler) proxmoxSetupScript(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	q := r.URL.Query()
	if q.Has("leg") {
		h.nodeLegScript(w, r)
		return
	}
	tokenID := q.Get("tokenId")
	if tokenID == "" {
		tokenID = pve.DefaultPlatformTokenID
	}
	gpu := false
	if v := q.Get("gpu"); v != "" {
		var err error
		if gpu, err = strconv.ParseBool(v); err != nil {
			httpx.WriteError(w, httpx.BadRequest("gpu must be true or false"))
			return
		}
	}
	managed := false
	if v := q.Get("managedServices"); v != "" {
		var err error
		if managed, err = strconv.ParseBool(v); err != nil {
			httpx.WriteError(w, httpx.BadRequest("managedServices must be true or false"))
			return
		}
	}
	var script string
	var err error
	switch boot, iso := q.Get("bootStorage"), q.Get("isoStorage"); {
	case q.Get("installation") != "":
		// The root command of one installation: its stores, and which token secrets the portal holds already.
		if boot != "" || iso != "" || q.Get("importStorage") != "" || q.Has("managedServices") {
			httpx.WriteError(w, httpx.BadRequest("installation goes without managedServices, bootStorage, isoStorage and importStorage: the installation's settings name the stores"))
			return
		}
		if h.platform == nil {
			httpx.WriteError(w, httpx.BadRequest("installation needs managed services (PROXCLOUD_PLATFORM_ENABLED=true)"))
			return
		}
		in, gerr := h.platform.Get(r.Context(), q.Get("installation"))
		if platformStoreErr(w, gerr) {
			return
		}
		sec, serr := h.platform.Secrets(r.Context(), in.ID)
		if httpx.WriteError(w, serr) {
			return
		}
		if h.esSvc == nil {
			httpx.WriteError(w, serviceNotFoundErr(in.ServiceID))
			return
		}
		es, eerr := h.esSvc.Get(r.Context(), in.ServiceID)
		if eerr != nil || es == nil {
			httpx.WriteError(w, serviceNotFoundErr(in.ServiceID))
			return
		}
		if q.Get("tokenId") == "" && es.PVEConfig().TokenID != "" { // the token the installation's provider is connected with
			tokenID = es.PVEConfig().TokenID
		}
		if sec == nil {
			sec = &platformlife.Secrets{}
		}
		e := pve.Enrollment{InstallationID: in.ID}
		for _, t := range []struct {
			tok  *platformlife.TokenCredential
			have *bool
		}{{sec.CAPI, &e.HaveCAPI}, {sec.CSI, &e.HaveCSI}} {
			if *t.have, err = tokenOpens(r.Context(), es, t.tok); err != nil {
				httpx.WriteError(w, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, "Proxmox did not say whether the stored secret of "+t.tok.TokenID+
					" still opens that token, so the root command cannot tell whose token it is: "+err.Error()+". Try again when Proxmox answers."))
				return
			}
		}
		script, err = pve.EnrollScript(tokenID, gpu, in.Spec.Storage.Import, in.Spec.Storage.Boot, in.Spec.Storage.ISO, e)
	case managed:
		if iso == "" {
			iso = pve.DefaultBootISOStorage
		}
		script, err = pve.ManagedSetupScript(tokenID, gpu, q.Get("importStorage"), boot, iso)
	case boot != "" || iso != "":
		err = fmt.Errorf("bootStorage and isoStorage go with managedServices=true")
	default:
		script, err = pve.PlatformSetupScript(tokenID, gpu, q.Get("importStorage"))
	}
	if err != nil {
		httpx.WriteError(w, httpx.BadRequest(err.Error()))
		return
	}
	writeScript(w, script)
}

func writeScript(w http.ResponseWriter, script string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fmt.Fprint(w, script)
}

// nodeLegScript answers the node leg command of an installation (platformlife.Installation.LegScript): the bridge and
// the network are the installation's, the tenant pool its provider's, and leg is the node's address, empty to keep the
// one it has. A layout or an address the command is not for is a 400 with the reason, a Proxmox that cannot be read a 502.
func (h *Handler) nodeLegScript(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k := range q {
		if k != "leg" && k != "installation" {
			httpx.WriteError(w, httpx.BadRequest("leg goes with installation only: the installation and its provider name everything else"))
			return
		}
	}
	if h.platform == nil || q.Get("installation") == "" {
		httpx.WriteError(w, httpx.BadRequest("leg needs installation, the id of a managed-services installation"))
		return
	}
	in, err := h.platform.Get(r.Context(), q.Get("installation"))
	if platformStoreErr(w, err) {
		return
	}
	portal := h.platformPortal(r.Context(), in)
	if portal == nil {
		httpx.WriteError(w, serviceNotFoundErr(in.ServiceID))
		return
	}
	es, err := h.esSvc.Get(r.Context(), in.ServiceID)
	if err != nil || es == nil {
		httpx.WriteError(w, serviceNotFoundErr(in.ServiceID))
		return
	}
	script, err := in.LegScript(r.Context(), portal.C, es.PVENetworkConfig(), strings.TrimSpace(q.Get("leg")))
	var refused *platformlife.LegRefused
	switch {
	case errors.As(err, &refused):
		httpx.WriteError(w, httpx.BadRequest(refused.Message))
	case err != nil:
		httpx.WriteError(w, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, "Could not read the SDN zones and vnets of Proxmox, which say whether a node needs a leg: "+err.Error()))
	default:
		writeScript(w, script)
	}
}

// tokenOpens reports whether the stored secret still opens its token on the cluster: one read with it. Proxmox
// answering 401 means it does not (the token was removed, or removed and made again for something else), and the root
// command must then stop on that token instead of marking it and writing its ACLs. Any other failure is an error: a
// Proxmox that does not answer must not turn the installation's own token into one the command tells root to remove.
func tokenOpens(ctx context.Context, es *externalservice.ExternalService, tok *platformlife.TokenCredential) (bool, error) {
	if tok == nil {
		return false, nil
	}
	c, err := platformlife.TokenClient(es, tok)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = c.Version(ctx)
	var ae *pve.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
		return false, nil
	}
	return err == nil, err
}

// checkDatacenterFirewall rejects a cluster whose datacenter firewall is off or cannot be read.
func checkDatacenterFirewall(ctx context.Context, cc *pve.Client) *httpx.HTTPError {
	fwOn, err := cc.DatacenterFirewallEnabled(ctx)
	if err != nil {
		return httpx.BadRequest("Proxmox preflight failed: cannot read the datacenter firewall options: " + err.Error())
	}
	if !fwOn {
		return httpx.BadRequest("Proxmox preflight failed: the datacenter firewall is disabled, so security groups and tenant network isolation are not enforced. Enable it under Datacenter > Firewall > Options.")
	}
	return nil
}

// tokenChecks reports a root@pam token, per ACL path every ProxCloudPlatform privilege
// the token lacks, and a token that can create API tokens for every user (pve.KubeMintForbidden). Warnings only: an operator may grant less on purpose (no GPUs,
// no EVPN) and the test must still pass.
func tokenChecks(ctx context.Context, cc *pve.Client, tokenID string) []PVECheck {
	out := []PVECheck{{ID: "token", Status: checkOK, Message: "Proxmox accepts the token " + tokenID + "."}}
	if strings.HasPrefix(tokenID, "root@pam!") {
		out[0] = PVECheck{ID: "token", Status: checkWarn, Message: "The token belongs to root@pam and has full rights on the cluster. Use a dedicated proxcloud@pve token with the ProxCloudPlatform role (see docs/proxmox-permissions.md)."}
	}
	for _, chk := range pve.PlatformPrivileges {
		missing, err := cc.MissingPrivileges(ctx, []pve.PrivCheck{chk})
		if err != nil {
			return append(out[:1], PVECheck{ID: "privileges", Status: checkWarn, Message: "Could not read the token's permissions: " + err.Error()})
		}
		c := PVECheck{ID: "privileges:" + chk.Path, Status: checkOK, Message: "The token holds what the portal needs on " + chk.Path + "."}
		if len(missing) > 0 {
			c.Status, c.Message = checkWarn, "Token lacks "+missing[0]+" (see docs/proxmox-permissions.md)"
		}
		out = append(out, c)
	}
	// Unreadable here means unreadable above, which returned.
	if held, _ := cc.HeldPrivileges(ctx, pve.KubeMintForbidden); len(held) > 0 {
		out = append(out, PVECheck{ID: "mint-scope", Status: checkWarn, Message: "Token holds " + strings.Join(held, "; ") + ": " + pve.KubeMintNarrowing})
	}
	return out
}

// importStoreWarnings reports what image import needs on its store beyond the role: deleting the downloaded
// file takes Datastore.Allocate, which the role holds nowhere.
func importStoreWarnings(ctx context.Context, cc *pve.Client, store string) []string {
	missing, err := cc.MissingPrivileges(ctx, []pve.PrivCheck{{Path: "/storage/" + store, Privs: []string{"Datastore.Allocate", "Datastore.AllocateTemplate"}}})
	if err != nil {
		return []string{"Could not read the token's permissions on the import store: " + err.Error()}
	}
	out := []string{}
	for _, m := range missing {
		out = append(out, "Token lacks "+m+": image import needs it, or uploaded files stay on the store (see docs/proxmox-permissions.md)")
	}
	return out
}

// gpuMappingWarnings says when the token sees none of the PCI mappings the provider offers as GPUs: every create of a GPU
// server is refused then.
func gpuMappingWarnings(es *externalservice.ExternalService, seen []pve.PCIMapping, err error) []string {
	if err != nil {
		return []string{"Could not read the PCI mappings to check config.gpus: " + err.Error()}
	}
	if slices.ContainsFunc(seen, func(m pve.PCIMapping) bool { return es.PVEGPUAliasOf(m.ID) != "" }) {
		return nil
	}
	var ids []string
	for _, mappings := range es.PVEGPUAliases() {
		ids = append(ids, mappings...)
	}
	slices.Sort(ids)
	return []string{pve.PCIMappingsHidden(ids)}
}

// bootISOWarnings says when the provider's Kubernetes bootstrap ISO store is unfit. A create refuses it, but clusters made
// earlier stay on it without a word: their move only ever goes to this store (docs/managed-k8s.md, "Bootstrap ISOs").
func bootISOWarnings(ctx context.Context, cc *pve.Client, store string) []string {
	caps, err := cc.DetectStorage(ctx)
	if err != nil {
		return []string{"Could not read the storages to check the Kubernetes bootstrap ISO store: " + err.Error()}
	}
	if p := pve.BootISOProblem(caps, store, store); p != "" {
		return []string{"Kubernetes bootstrap ISO store (setting isoStorage): " + p + ". Cluster creates on this provider answer 409, and existing clusters keep their join tokens there."}
	}
	return nil
}

// storeReachWarnings names each network store outside the networks tenants are dropped from. A tenant network
// leaves through its exit node's NAT under the node's address, which an export to the nodes admits, and these stores
// hold seed CDs with user-data, templates and disks.
func storeReachWarnings(ctx context.Context, cc *pve.Client, blocked []string) []string {
	defs, err := cc.ListStorage(ctx)
	if err != nil {
		return []string{"Could not read the storages to check that tenants cannot reach them: " + err.Error()}
	}
	mgmt, _, err := cc.ManagementCIDRs(ctx)
	if err != nil {
		return []string{"Could not read the node networks to check that tenants cannot reach the storages: " + err.Error()}
	}
	return unblockedStores(defs, append(mgmt, blocked...), func(host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip4", host)
	})
}

// prefixes parses networks and single addresses, and leaves out what is neither.
func prefixes(cidrs []string) []netip.Prefix {
	var nets []netip.Prefix
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			nets = append(nets, p.Masked())
		} else if a, err := netip.ParseAddr(c); err == nil {
			nets = append(nets, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return nets
}

func unblockedStores(defs []pve.StorageDef, blocked []string, lookup func(string) ([]net.IP, error)) []string {
	nets := prefixes(blocked)
	out := []string{}
	for _, d := range defs {
		if d.Disable == 1 {
			continue
		}
	hosts:
		for _, host := range storeHosts(d) {
			ips := []net.IP{net.ParseIP(host)}
			if ips[0] == nil {
				var err error
				if ips, err = lookup(host); err != nil || len(ips) == 0 {
					out = append(out, fmt.Sprintf("Could not resolve %s, a server of storage %s, to check that tenants cannot reach it", host, d.Storage))
					continue
				}
			}
			for _, ip := range ips {
				a, _ := netip.AddrFromSlice(ip)
				if !slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) }) {
					out = append(out, fmt.Sprintf("Storage %s (%s at %s) is outside blockedCidrs and the nodes' management networks: a tenant network reaches it through the nodes' NAT, under a node's address, and only the store's own access control then keeps seed CDs and disks there from it. Add %s to blockedCidrs and export the store to the node addresses only (docs/cloud-integration.md).", d.Storage, d.Type, host, a.Unmap()))
					break hosts
				}
			}
		}
	}
	return out
}

// storeHosts lists the addresses a network store is reached at: the file server, an external Ceph's monitors
// (`10.0.0.1 10.0.0.2`, `a:6789;b`, `[v2:a:3300/0,v1:a:6789/0]`), the iSCSI portal.
// ponytail: rbd and cephfs without monhost use the nodes' own Ceph, whose monitors this does not look up.
func storeHosts(d pve.StorageDef) []string {
	var raw string
	switch d.Type {
	case "nfs", "cifs", "glusterfs":
		raw = d.Server
	case "rbd", "cephfs":
		raw = d.Monhost
	case "iscsi", "iscsidirect":
		raw = d.Portal
	}
	var out []string
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ' ' || r == ',' || r == ';' }) {
		f = strings.Trim(f, "[]")
		f = strings.TrimPrefix(strings.TrimPrefix(f, "v1:"), "v2:")
		f, _, _ = strings.Cut(f, "/")
		if h, _, err := net.SplitHostPort(f); err == nil {
			f = h
		}
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// checkNodeFirewalls rejects a cluster where an online node still runs the stock
// iptables firewall: it ignores FORWARD rules, so tenant network isolation
// would be silently off on that node.
func checkNodeFirewalls(ctx context.Context, cc *pve.Client) *httpx.HTTPError {
	legacy, err := cc.NodesWithoutNFTables(ctx)
	if err != nil {
		return httpx.BadRequest("Proxmox preflight failed: cannot read the node firewall options: " + err.Error())
	}
	if len(legacy) > 0 {
		return httpx.BadRequest("Proxmox preflight failed: node " + strings.Join(legacy, ", ") + " runs the legacy iptables firewall, which ignores the FORWARD rules that isolate tenant networks. Set nftables: 1 under Node > Firewall > Options on every node, then restart its guests.")
	}
	return nil
}

// checkPublicNetworks rejects a public network on a bridge that carries a node's
// own IP or default gateway: a public NIC there gives tenant VMs L2 next to the
// hypervisor's management address.
func checkPublicNetworks(ctx context.Context, cc *pve.Client, pns []externalservice.PVEPublicNetwork) *httpx.HTTPError {
	if len(pns) == 0 {
		return nil
	}
	mgmt, err := cc.ManagementBridges(ctx)
	if err != nil {
		return httpx.BadRequest("Proxmox preflight failed: cannot read the node networks: " + err.Error())
	}
	for _, pn := range pns {
		if node, ok := mgmt[pn.ID]; ok {
			return httpx.BadRequest(fmt.Sprintf("Proxmox preflight failed: public network %q is the management bridge on node %s. Use a dedicated bridge for public NICs.", pn.ID, node))
		}
	}
	return nil
}

// pveAuthConfig builds the pve.Config to test: the body's, or the stored provider's when the body has no secret. With
// overlay the fields the body does carry replace the stored ones, so an edited form is tested with the stored secret
// before it is saved. overlay is for callers who may change the provider: sending the stored secret to an address of
// the caller's choosing hands it over, so a caller who can only read gets the stored config as it is.
func pveAuthConfig(req pveAuthReq, es *externalservice.ExternalService, overlay bool) (pve.Config, bool) {
	var cfg pve.Config
	stored := es != nil && req.TokenSecret == ""
	if stored {
		if cfg = es.PVEConfig(); !overlay {
			return cfg, true
		}
	} else {
		cfg.Secret = req.TokenSecret
	}
	cfg.APIURL = valueOr(req.APIURL, cfg.APIURL)
	cfg.CACert = valueOr(req.CACert, cfg.CACert)
	cfg.TokenID = valueOr(req.TokenID, cfg.TokenID)
	cfg.Fingerprint = valueOr(req.Fingerprint, cfg.Fingerprint)
	cfg.InsecureTLS = valueOr(req.InsecureTLS, cfg.InsecureTLS)
	if req.APIURLs != nil {
		cfg.APIURLs = req.APIURLs
	}
	return cfg, stored || (cfg.APIURL != "" && cfg.TokenID != "" && cfg.Secret != "")
}

// ActionConnectionTest is the audit action of a Proxmox connection test that sent the stored token secret elsewhere.
const ActionConnectionTest = "CONNECTION_TEST"

// pveAuthAuditEvent is the audit event of a connection test that sends the stored token secret to an address, or
// under a certificate trust, the stored provider does not hold: an edited form tested before Save. The route is not
// audited otherwise (auditSkip: it is a read) and the provider does not change, so nothing else records where the
// secret went. ok is false for a test with its own secret or with the stored connection. Written whatever the outcome:
// a failed test has sent the secret too.
func pveAuthAuditEvent(r *http.Request, req pveAuthReq, es *externalservice.ExternalService, cfg pve.Config, herr *httpx.HTTPError) (audit.AuditEvent, bool) {
	if es == nil || req.TokenSecret != "" {
		return audit.AuditEvent{}, false
	}
	target := func(c pve.Config) map[string]any {
		return map[string]any{"apiUrl": c.APIURL, "apiUrls": append([]string{}, c.APIURLs...), "caCert": c.CACert,
			"fingerprint": c.Fingerprint, "insecureTls": c.InsecureTLS}
	}
	changes := audit.DiffSnapshots(target(es.PVEConfig()), target(cfg))
	if len(changes) == 0 {
		return audit.AuditEvent{}, false
	}
	actor := adminActor(r)
	ev := audit.AdminEvent(actor, actor)
	ev.EventContext = audit.ContextPlatform
	ev.Action = ActionConnectionTest
	ev.ResourceType = "EXTERNAL_SERVICE"
	ev.ResourceID = es.ID
	ev.ResourceDisplayName = es.Name
	ev.ResourceMetadata = map[string]any{"operation": "proxmox-auth", "storedSecret": true, "apiUrl": cfg.APIURL, "apiUrls": cfg.APIURLs}
	ev.Changes = changes
	ev.Outcome = audit.OutcomeSuccess
	if herr != nil {
		ev.Outcome, ev.ErrorMessage = audit.OutcomeFailure, herr.Msg
	}
	if ev.Actor != nil {
		ev.Actor.IPAddress = clientIP(r)
		ev.Actor.UserAgent = r.UserAgent()
	}
	return ev, true
}

func valueOr[T any](p *T, fallback T) T {
	if p != nil {
		return *p
	}
	return fallback
}

// proxmoxMigrateServer moves a VM to another node: POST /service/{id}/server/{vmid}/migrate {target}. Operator only,
// for maintenance. Waits for the migration; a large disk without a replica takes as long as its copy.
func (h *Handler) proxmoxMigrateServer(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if !es.IsProxmox() || h.pveFor == nil {
		httpx.WriteError(w, httpx.BadRequest("Migration needs a Proxmox VE provider"))
		return
	}
	vmid, err := strconv.Atoi(chi.URLParam(r, "vmid"))
	var req struct {
		Target string `json:"target"`
	}
	if err != nil || json.NewDecoder(r.Body).Decode(&req) != nil || req.Target == "" {
		httpx.WriteError(w, httpx.BadRequest("A numeric vmid and a target node are required"))
		return
	}
	ps, err := h.pveFor(es)
	if err != nil {
		httpx.WriteError(w, httpx.BadRequest("Proxmox connection failed: "+err.Error()))
		return
	}
	if err := ps.MigrateServer(context.WithoutCancel(r.Context()), vmid, req.Target); err != nil {
		var ce *pve.ConflictError
		if errors.As(err, &ce) {
			httpx.WriteError(w, httpx.NewError(http.StatusConflict, http.StatusConflict, ce.Msg))
			return
		}
		httpx.WriteError(w, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, err.Error()))
		return
	}
	httpx.OK(w, map[string]any{"target": req.Target})
}

// proxmoxSortGPUs gives a stopped server its GPUs in the order of their places (pve.Service.SortGPUs):
// POST /service/{id}/server/{vmid}/sort-gpus. sorted is false when they were in order already. Operator only: a tenant may
// have chosen devices by number in the guest.
func (h *Handler) proxmoxSortGPUs(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	vmid, err := strconv.Atoi(chi.URLParam(r, "vmid"))
	if err != nil || !es.IsProxmox() || h.pveFor == nil {
		httpx.WriteError(w, httpx.BadRequest("Sorting GPUs needs a Proxmox VE provider and a numeric vmid"))
		return
	}
	ps, err := h.pveFor(es)
	if err != nil {
		httpx.WriteError(w, httpx.BadRequest("Proxmox connection failed: "+err.Error()))
		return
	}
	sorted, err := ps.SortGPUs(r.Context(), vmid, es.PVEGPUAliasOf)
	var refused *pve.ConflictError
	var missing *pve.NotFoundError
	switch {
	case errors.As(err, &refused):
		httpx.WriteError(w, httpx.NewError(http.StatusConflict, http.StatusConflict, refused.Msg))
	case errors.As(err, &missing):
		httpx.WriteError(w, httpx.NotFound(missing.Msg))
	case err != nil:
		httpx.WriteError(w, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, err.Error()))
	default:
		httpx.OK(w, map[string]any{"sorted": sorted})
	}
}

// proxmoxDetectStorage is the admin "Re-detect capabilities" action: detect every cluster
// storage now and persist config.capabilities. The answer is what was stored plus proposedProfiles,
// the storage profiles pve.ProposeProfiles suggests for those storages under the provider's class overrides; nothing of the proposal is
// stored, the operator saves the profiles they confirm.
func (h *Handler) proxmoxDetectStorage(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if !es.IsProxmox() || h.pveFor == nil {
		httpx.WriteError(w, httpx.BadRequest("Storage detection needs a Proxmox VE provider"))
		return
	}
	ps, err := h.pveFor(es)
	if err != nil {
		httpx.WriteError(w, httpx.BadRequest("Proxmox connection failed: "+err.Error()))
		return
	}
	caps, err := h.esSvc.DetectPVECapabilities(r.Context(), es, ps.C)
	if err != nil {
		httpx.WriteError(w, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, "Storage detection failed: "+err.Error()))
		return
	}
	httpx.OK(w, pveDetectResponse{caps, es.PVEProposedProfiles(caps.Storages)})
}

// proxmoxFirewallSize answers how many rules and set entries the provider's datacenter firewall file holds, with the
// line above which the operator is warned (pve.FirewallFileWarnLines). Read live: one list per group and per set.
func (h *Handler) proxmoxFirewallSize(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if !es.IsProxmox() || h.pveFor == nil {
		httpx.WriteError(w, httpx.BadRequest("The firewall file belongs to a Proxmox VE provider"))
		return
	}
	ps, err := h.pveFor(es)
	if err != nil {
		httpx.WriteError(w, httpx.BadRequest("Proxmox connection failed: "+err.Error()))
		return
	}
	lines, err := ps.FirewallFileLines(r.Context())
	if err != nil {
		httpx.WriteError(w, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, "Reading the firewall file failed: "+err.Error()))
		return
	}
	httpx.OK(w, map[string]int{"lines": lines, "warnAbove": pve.FirewallFileWarnLines})
}

// pveDetectResponse is the detect answer: config.capabilities as stored (detectedAt, storages: the installer reads
// them) plus the proposal.
type pveDetectResponse struct {
	externalservice.PVECapabilities
	ProposedProfiles map[string]any `json:"proposedProfiles"`
}

// proxmoxStorageClasses handles PUT /service/{id}/storage-classes: body {"<storage>": class}
// sets config.storageClasses.<storage>.class (the admin override, wins over the detected
// class); "" clears it. The installer's suggestedClass is kept as-is.
func (h *Handler) proxmoxStorageClasses(w http.ResponseWriter, r *http.Request) {
	h.serviceFieldSet(w, r, applyStorageClasses)
}

func applyStorageClasses(req *http.Request, doc pgdoc.M) *httpx.HTTPError {
	var body map[string]string
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return httpx.BadRequest("Invalid request body")
	}
	classes := ensureMap(ensureConfig(doc), "storageClasses")
	for id, class := range body {
		if class != "" && !pve.ValidClass(class) {
			return httpx.BadRequest(fmt.Sprintf("class for %q must be one of: performance, standard, capacity", id))
		}
		entry := ensureMap(classes, id)
		if class == "" {
			delete(entry, "class")
		} else {
			entry["class"] = class
		}
	}
	return nil
}

// validatePVEStorageProfiles checks a storageProfiles save against a fresh storage detection
// of the stored provider and, when it passes, refreshes config.capabilities with it. No pve
// factory wired (unit tests) = no live cluster to check against → skipped.
func (h *Handler) validatePVEStorageProfiles(req *http.Request, cfg pgdoc.M, raw any) *httpx.HTTPError {
	if h.pveFor == nil || h.esSvc == nil {
		return nil
	}
	es, err := h.esSvc.Get(req.Context(), chi.URLParam(req, "id"))
	if err != nil {
		return httpx.BadRequest("Cannot validate storage profiles: " + err.Error())
	}
	ps, err := h.pveFor(es)
	if err != nil {
		return httpx.BadRequest("Cannot validate storage profiles: " + err.Error())
	}
	caps, err := ps.C.DetectStorage(req.Context())
	if err != nil {
		return httpx.BadRequest("Cannot validate storage profiles: storage detection failed: " + err.Error())
	}
	if err := externalservice.ValidatePVEStorageProfiles(raw, caps, cfg["storageClasses"]); err != nil {
		return httpx.BadRequest(err.Error())
	}
	cfg["capabilities"] = externalservice.PVECapabilities{DetectedAt: time.Now().UTC(), Storages: caps}
	return nil
}

// meteringWait is one project of a Proxmox provider whose metering waits (cloud.UnprovedProject).
type meteringWait struct {
	ProjectID      string    `json:"projectId"`
	Project        string    `json:"project"`
	LastOKAt       time.Time `json:"lastOkAt"`
	Reason         string    `json:"reason"`
	BillingStopped bool      `json:"billingStopped"`
}

// meteringWaits lists the projects the last sample could not prove, by name. One the sampler no longer asks for (it
// was disabled or deleted meanwhile) stays in the state and is not listed: its last failure is older than that sample.
func meteringWaits(m *cloud.MeterState, now time.Time) []meteringWait {
	var out []meteringWait
	if m == nil {
		return nil
	}
	for id, u := range m.Unproved {
		if m.LastOKAt == nil || !u.At.Before(*m.LastOKAt) {
			out = append(out, meteringWait{ProjectID: id, Project: u.Name, LastOKAt: u.LastOKAt, Reason: u.Reason, BillingStopped: m.ProjectStale(id, now)})
		}
	}
	slices.SortFunc(out, func(a, b meteringWait) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.ProjectID, b.ProjectID))
	})
	return out
}
