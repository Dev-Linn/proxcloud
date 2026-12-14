package platformlife

import (
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	distref "github.com/distribution/reference"
)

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
	if s.StorageProfile != "std" || s.TenantSizeGiB < 1 || s.TenantSizeGiB > 65536 || s.InternalCapacityGiB < 1 || s.InternalCapacityGiB > 65536 {
		return "", nil, errors.New("platform: both stores need explicit capacities on std")
	}
	domain := strings.TrimSuffix(strings.TrimSpace(siteDomain), ".")
	if !s.PathStyle || len(domain) > 250 || !storeSiteDomain.MatchString(domain) || s.Host != "s3."+domain {
		return "", nil, errors.New("platform: expected path-style S3 at the site hostname")
	}
	if len(s.TLSSecretRef) > 253 || !storeTLSName.MatchString(s.TLSSecretRef) ||
		s.TLSSecretRef == objectStoreTenant+"-root" || s.TLSSecretRef == objectStoreInternal+"-root" {
		return "", nil, errors.New("platform: expected a separate gateway TLS Secret name")
	}
	if !gatewayImagePinned(image) {
		return "", nil, errors.New("platform: the gateway image must be pinned by digest")
	}
	// Validate checked the network prefix and pool. Check both the desired
	// and last recorded assignments: a new spec need not have been applied.
	ip, err := netip.ParseAddr(s.GatewayIP)
	prefix, _ := netip.ParsePrefix(in.Spec.Network.Prefix)
	pool, ok := parseRange("", in.Spec.Clusters[0].MetalLBRange, prefix, func(string, ...any) {})
	if err != nil || !ip.Is4() || ip.As4()[0] == 0 || ip.IsLoopback() || ip.As4()[0] >= 224 || !ok || !pool.contains(ip) {
		return "", nil, errors.New("platform: expected a gateway IPv4 address in the workload MetalLB pool")
	}
	if (in.Spec.Access.ArgoCD != nil && in.Spec.Access.ArgoCD.Address == s.GatewayIP) || in.Status.ArgoCDURL == "https://"+s.GatewayIP ||
		(in.Spec.sandboxMode() != "" && in.Spec.Sandbox.ProxyAddress == s.GatewayIP) || (in.Status.Sandbox != nil && in.Status.Sandbox.ProxyAddress == s.GatewayIP) {
		return "", nil, errors.New("platform: the gateway address is already assigned")
	}
	return route.Namespace, map[string]any{
		"image": image, "address": s.GatewayIP, "tlsSecretName": s.TLSSecretRef,
		"s3": map[string]any{"hostname": s.Host, "tenantNamespace": route.Tenant, "internalNamespace": route.Internal},
	}, nil
}
