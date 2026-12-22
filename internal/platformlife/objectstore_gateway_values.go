package platformlife

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	distref "github.com/distribution/reference"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
)

// storeGatewayAddressProblem names why ip is not a usable store load balancer address on the installation ("" when
// it is): IPv4 in the workload MetalLB pool, not already assigned to ArgoCD or the sandbox proxy (desired or last
// recorded). storeGatewayValues, gatewayChartValues and the admin checks share it.
func storeGatewayAddressProblem(in *Installation, ip string) error {
	addr, err := netip.ParseAddr(ip)
	prefix, _ := netip.ParsePrefix(in.Spec.Network.Prefix)
	pool, ok := parseRange("", in.Spec.Clusters[0].MetalLBRange, prefix, func(string, ...any) {})
	if err != nil || !addr.Is4() || addr.As4()[0] == 0 || addr.IsLoopback() || addr.As4()[0] >= 224 || !ok || !pool.contains(addr) {
		return errors.New("platform: expected a gateway IPv4 address in the workload MetalLB pool")
	}
	if in.Spec.storeGatewayTaken(ip) != "" || in.Status.storeGatewayTaken(ip) != "" {
		return errors.New("platform: the gateway address is already assigned")
	}
	return nil
}

// storeGatewayTaken names the setting that gives ip to ArgoCD or sandbox-proxy, "" when none does.
func (s Spec) storeGatewayTaken(ip string) string {
	switch {
	case s.Access.ArgoCD != nil && s.Access.ArgoCD.Address == ip:
		return "spec.access.argocd.address"
	case s.sandboxMode() != "" && s.Sandbox.ProxyAddress == ip:
		return "spec.sandbox.proxyAddress"
	}
	return ""
}

// storeGatewayTaken names who a run last gave ip to: ArgoCD or sandbox-proxy, "" when neither.
func (st *Status) storeGatewayTaken(ip string) string {
	switch {
	case st.ArgoCDURL == "https://"+ip:
		return "the address the platform's ArgoCD has until an apply moves it"
	case st.Sandbox != nil && st.Sandbox.ProxyAddress == ip:
		return "the address sandbox-proxy has until an apply moves it"
	}
	return ""
}

// validateStoreGatewayTaken refuses a gateway address of ArgoCD's or sandbox-proxy's: MetalLB gives an address once. On a
// save (stored is set) an address that is new to the store block must also be free of what a run recorded. A clash
// v0.16.0 stored does not stop a save of other settings, since the block itself cannot be edited; Check names it.
func (in *Installation) validateStoreGatewayTaken(bad func(string, ...any), stored *Spec) {
	st := in.Spec.ObjectStore
	if !st.enabled() {
		return
	}
	kept := stored != nil && stored.ObjectStore.enabled() && stored.ObjectStore.GatewayIP == st.GatewayIP
	taken := in.Spec.storeGatewayTaken(st.GatewayIP)
	switch {
	case taken != "" && kept && stored.storeGatewayTaken(st.GatewayIP) == taken:
		return
	case taken == "" && stored != nil && !kept:
		taken = in.Status.storeGatewayTaken(st.GatewayIP)
	}
	if taken != "" {
		bad("spec.objectStore.gatewayIP %s is already %s: the store gateway needs an address of its own in the load balancer range", st.GatewayIP, taken)
	}
}

// storeGatewayHolders names the LoadBalancer Services of the platform cluster that have the store gateway's address, or
// ask MetalLB for it, and are not the gateway chart's own two. leaving are those this apply takes the address from
// before it creates the claims: ArgoCD at another address or at none in the settings (the claims' wave), sandbox-proxy
// with sandboxes switched off (stage cluster).
func (in *Installation) storeGatewayHolders(svcs []map[string]any, gatewayNS string) (staying, leaving []string) {
	ip := in.Spec.ObjectStore.GatewayIP
	for _, s := range svcs {
		ns, name := str(s, "metadata", "namespace"), str(s, "metadata", "name")
		if str(s, "spec", "type") != "LoadBalancer" || !serviceHolds(s, ip) {
			continue
		}
		if ns == gatewayNS && (name == "gateway-"+servicesGateway || name == "gateway-"+servicesGateway+"-admin") {
			if dig(s, "status", "loadBalancer", "ingress") != nil {
				return nil, nil // the gateway has it: who else asks for it waits in vain
			}
			continue
		}
		if (ns == argoNamespace && name == argoServer || ns == sandboxNamespace && name == "sandbox-proxy" && in.Spec.sandboxMode() == "") && in.Spec.storeGatewayTaken(ip) == "" {
			leaving = append(leaving, ns+"/"+name)
		} else {
			staying = append(staying, ns+"/"+name)
		}
	}
	return staying, leaving
}

// storeGatewayHeld is what the Check row and the run say of the Services that stand in the way.
func storeGatewayHeld(ip string, holders []string) string {
	return fmt.Sprintf("spec.objectStore.gatewayIP %s is taken: Service %s of the platform cluster has it, so the store gateway would get no address. "+
		"Free the address (move or delete that Service), then apply again.", ip, strings.Join(holders, ", "))
}

// storeAdminSources returns the CIDRs allowed to reach the store admin ports (AdminSources, or the seed's API
// sources when empty) after checking each is an IPv4 CIDR narrower than /0 that StrictCIDRs accepts.
func storeAdminSources(store *ObjectStoreSpec, seedSources []string) ([]string, error) {
	src := store.adminSources(seedSources)
	if len(src) == 0 || len(src) > maxAPISources {
		return nil, fmt.Errorf("platform: the store admin sources need one to %d CIDRs", maxAPISources)
	}
	if err := cloud.StrictCIDRs(src, nil); err != nil {
		return nil, fmt.Errorf("spec.objectStore.adminSources: %v", err)
	}
	for _, c := range src {
		if p, err := netip.ParsePrefix(c); err != nil || !p.Addr().Is4() || p.Bits() == 0 {
			return nil, fmt.Errorf("spec.objectStore.adminSources %q is not an IPv4 CIDR narrower than /0", c)
		}
	}
	return src, nil
}

// ObjectStoreSourceProblems names every adminSources CIDR that overlaps the tenant pool, a sandbox network or a
// public network (the same rule as SiteProblems for spec.seed.apiSources): a tenant must never reach the admin ports.
func (in *Installation) ObjectStoreSourceProblems(site Site) []string {
	s := in.Spec.ObjectStore
	if !s.enabled() {
		return nil
	}
	src := s.adminSources(in.Spec.Seed.APISources)
	tenant := map[string][]string{"cidrPool": {site.CIDRPool}, "sandboxCidrs": site.Sandbox, "public networks": site.Public}
	var out []string
	for _, what := range []string{"cidrPool", "sandboxCidrs", "public networks"} {
		for _, c := range tenant[what] {
			p, err := netip.ParsePrefix(strings.TrimSpace(c))
			if err != nil {
				continue
			}
			for _, raw := range src {
				if a, err := netip.ParsePrefix(raw); err == nil && a.Overlaps(p) {
					out = append(out, fmt.Sprintf("spec.objectStore.adminSources %s overlaps %s %s: tenants must not reach the store admin ports", a, what, p))
				}
			}
		}
	}
	return out
}

var (
	storeSiteDomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)+$`)
	storeTLSName    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	// Restrict the parsed OCI name to the subset accepted by the gateway chart.
	storeGatewayImage = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(:[0-9]{1,5})?(/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[a-f0-9]{64}$`)
)

func gatewayImagePinned(image string) bool {
	if !storeGatewayImage.MatchString(image) {
		return false
	}
	ref, err := distref.ParseNamed(image)
	if err != nil {
		return false
	}
	if _, port, hasPort := strings.Cut(distref.Domain(ref), ":"); hasPort {
		value, err := strconv.ParseUint(port, 10, 16)
		return err == nil && value > 0
	}
	return true
}

// storeGatewayValues previews overrides for the gateway chart's defaults. The
// image comes from release metadata, never the installation form. Helm supplies
// the disabled default and the request limits. There is no activation path here.
// An address in range is not a reservation, nor proof the live address is free.
func storeGatewayValues(b *BOM, in *Installation, siteDomain, image string) (namespace string, values map[string]any, err error) {
	route, err := b.storeGateway()
	if err != nil {
		return "", nil, err
	}
	if in == nil || in.Spec.ObjectStore == nil || !in.Spec.ObjectStore.Enabled || len(in.Spec.Clusters) != 1 {
		return "", nil, errors.New("platform: gateway needs object storage on one workload cluster")
	}
	if in.Validate() != nil {
		return "", nil, errors.New("platform: invalid installation for the gateway preview")
	}
	s := in.Spec.ObjectStore
	domain := strings.TrimSuffix(strings.TrimSpace(siteDomain), ".")
	if !s.PathStyle || len(domain) > 250 || !storeSiteDomain.MatchString(domain) || s.Host != "s3."+domain {
		return "", nil, errors.New("platform: expected path-style S3 at the site hostname")
	}
	if !storeTLSSecretNameOK(s.storeTLSSecretName()) {
		return "", nil, errors.New("platform: expected a separate gateway TLS Secret name")
	}
	if why := objectStoreTLSProblem(s); why != "" {
		return "", nil, errors.New(why)
	}
	if !gatewayImagePinned(image) {
		return "", nil, errors.New("platform: the gateway image must be pinned by digest")
	}
	// Validate checked the network prefix and pool. Check both the desired
	// and last recorded assignments: a new spec need not have been applied.
	if err := storeGatewayAddressProblem(in, s.GatewayIP); err != nil {
		return "", nil, err
	}
	adminSources, err := storeAdminSources(s, in.Spec.Seed.APISources)
	if err != nil {
		return "", nil, err
	}
	return route.Namespace, map[string]any{
		"image": image, "address": s.GatewayIP, "tlsSecretName": s.storeTLSSecretName(), "tls": storeGatewayTLSValues(s),
		"s3": map[string]any{"hostname": s.Host, "tenantNamespace": route.Tenant, "internalNamespace": route.Internal,
			"adminSources": adminSources},
	}, nil
}
