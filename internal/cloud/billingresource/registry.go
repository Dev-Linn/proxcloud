package billingresource

import (
	"context"
	"slices"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// RegistryProvider maps a REGISTRY row (what a project has stored in the platform's container registry, as measured) → a
// "registry" BillingResource: `size_gb`, rounded up to whole GB like a bucket's.
//
// The size goes up and down on one bill item, so the rate is variable (no money cap that an item which shrank would be
// frozen at). Each minute or hour is billed at the size measured last when it ended, however late its charge runs and also
// when no charge closed it: the row keeps its sizes (RegistrySizes), and those before the moment that is charged go along as
// Past. A time with nothing stored costs nothing, whatever is priced, and one without a price stays free (SkipInterval).
type RegistryProvider struct{}

func NewRegistryProvider() *RegistryProvider { return &RegistryProvider{} }

func (p *RegistryProvider) Type() string { return cloud.TypeRegistry }

func (p *RegistryProvider) GetBillingInformation(_ context.Context, bc billingapi.BillingContext, cr *cloud.CloudResource) ([]*billingapi.BillingResource, error) {
	sizes := registrySizes(cr.Data["sizes"])
	if len(sizes) == 0 {
		sizes = []registrySize{{gb: sizeGB(cr.Data["usedBytes"])}}
	}
	var size float64
	var past []billingapi.PastValues
	var empty []billingapi.Interval
	stored := false // anything in this cycle: a month with nothing is not billed, also with a price on existence
	for i, s := range sizes {
		if i > 0 {
			if !bc.At.IsZero() && s.at.After(bc.At) {
				break
			}
			// The unit that ends as the new size is measured counts at the new one already, as a charge at that moment does.
			past = append(past, billingapi.PastValues{Until: s.at.Add(-1), Values: map[string]any{"size_gb": size}})
		}
		size = s.gb
		until := bc.At.Add(1)
		if i+1 < len(sizes) {
			until = sizes[i+1].at
		}
		if s.gb == 0 {
			empty = append(empty, billingapi.Interval{From: s.at.Add(-1), To: until})
		}
		stored = stored || s.gb > 0 && (i+1 == len(sizes) || until.After(bc.CycleStart))
	}
	return []*billingapi.BillingResource{{
		ResourceID:            cr.ID,
		ProjectID:             cr.ProjectID,
		ResourceType:          "registry",
		Values:                map[string]any{"display_name": "Container registry", "size_gb": size},
		BillingResourceType:   registryType(),
		VariableRate:          true,
		NotEligibleForBilling: !stored,
		SkipInterval:          true,
		Unobserved:            empty,
		Past:                  past,
	}}, nil
}

// registrySizesKept is how late a pass can run and still find the size of its hour, one that an operator replays by hand
// included.
const registrySizesKept = 7 * 24 * time.Hour

type registrySize struct {
	at time.Time
	gb float64
}

// registrySizes reads a row's sizes: oldest first, each until the next one.
func registrySizes(v any) (out []registrySize) {
	list, _ := v.([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		if at, err := time.Parse(time.RFC3339Nano, str(m["at"])); err == nil {
			out = append(out, registrySize{at, numOf(m["gb"])})
		}
	}
	return out
}

// RegistrySizes is a REGISTRY row's `sizes` with one more measurement: the whole GB that are billed, each with the time it
// was first measured at. A measurement that is not newer than the last one takes its place.
//
// ponytail: one entry per change, so a project that crosses a whole GB at every measurement keeps 2016 of them. Keep the
// last one of each hour if rows ever get that large.
func RegistrySizes(before any, bytes int64, at time.Time) []any {
	sizes := slices.DeleteFunc(registrySizes(before), func(s registrySize) bool { return !s.at.Before(at) })
	if gb := sizeGB(bytes); len(sizes) == 0 || sizes[len(sizes)-1].gb != gb {
		sizes = append(sizes, registrySize{at, gb})
	}
	for len(sizes) > 1 && sizes[1].at.Before(at.Add(-registrySizesKept)) {
		sizes = sizes[1:]
	}
	out := make([]any, len(sizes))
	for i, s := range sizes {
		out[i] = map[string]any{"at": s.at.UTC().Format(time.RFC3339Nano), "gb": s.gb}
	}
	return out
}

func registryType() *billingapi.BillingResourceType {
	return &billingapi.BillingResourceType{ResourceType: "registry", Attributes: []billingapi.ResourceAttribute{
		{Name: "display_name", Type: "string"}, {Name: "size_gb", Type: "number"},
	}}
}
