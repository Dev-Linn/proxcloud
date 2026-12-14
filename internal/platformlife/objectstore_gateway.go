package platformlife

import "errors"

// storeGatewayRoute is a projection of a validated BOM, not evidence that a
// service exists. No installation setting can select this route yet.
type storeGatewayRoute struct {
	Namespace string
	Tenant    string
	Internal  string
}

// storeGateway resolves roles by workload component name, not chart name,
// namespace spelling, order or the first occurrence of the objectstore feature.
// The internal namespace is for the chart's separation check, never a fallback.
func (b *BOM) storeGateway() (storeGatewayRoute, error) {
	if b == nil {
		return storeGatewayRoute{}, errors.New("platform: missing gateway BOM")
	}
	if err := b.Validate(); err != nil {
		return storeGatewayRoute{}, err
	}
	var route storeGatewayRoute
	for _, c := range b.Components {
		if c.Cluster != ClusterWorkload {
			continue
		}
		switch c.Name {
		case servicesGateway:
			route.Namespace = c.Namespace
		case objectStoreTenant:
			route.Tenant = c.Namespace
		case objectStoreInternal:
			route.Internal = c.Namespace
		}
	}
	if route.Namespace == "" || route.Tenant == "" || route.Internal == "" {
		return storeGatewayRoute{}, errors.New("platform: S3 needs the gateway and both object stores")
	}
	return route, nil
}
