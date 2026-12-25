// Package billingapi is the wire contract between the two halves of the charge flow:
// the RESOLUTION half (proxcloud: read the cloud-resource cache and turn it into billable units)
// and the RATING half (the billing service: price those units onto a bill).
//
// It is deliberately a LEAF package — standard library only, no proxcloud imports — so that both
// sides can depend on it once billing is extracted into its own module. Nothing here may import
// internal/cloud or internal/platform/pricing; the mapping to the rating engine's own types lives
// on the rating side (see pricing.FromAPIResources).
//
// # Numeric fidelity
//
// BillingResource.Values ends up persisted verbatim as BillItem.Metadata on the bill, and its
// numbers are also what the rating engine prices. Decoding numbers into float64 (encoding/json's
// default for `any`) would silently round integers above 2^53 and reformat decimals, so every
// decode path in this package uses json.Decoder.UseNumber(): numbers arrive as json.Number, which
// preserves the literal exactly and re-encodes byte-identically. The rating engine's toDecimal
// already accepts json.Number, so rating is unaffected.
//
// Always decode with UnmarshalResources / NewDecoder rather than plain json.Unmarshal.
package billingapi

import (
	"bytes"
	"encoding/json"
	"io"
	"time"
)

// BillingResource is one billable unit as it crosses the wire — the serializable projection of the
// rating engine's resource. Field-for-field identical to pricing.BillingResource so the mapping
// stays mechanical.
type BillingResource struct {
	ResourceID            string               `json:"resourceId"`
	ProjectID             string               `json:"projectId"`
	ResourceType          string               `json:"resourceType"`
	CreatedAt             *time.Time           `json:"createdAt,omitempty"`
	DeletedAt             *time.Time           `json:"deletedAt,omitempty"`
	DisplayPrice          bool                 `json:"displayPrice"`
	Values                map[string]any       `json:"values,omitempty"`
	NotEligibleForBilling bool                 `json:"notEligibleForBilling"`
	SkipInterval          bool                 `json:"skipInterval,omitempty"` // time not billed now (not eligible, or rated to nothing) is not billed later
	BillingResourceType   *BillingResourceType `json:"billingResourceType,omitempty"`
	// The three fields below describe a resource that is charged by its running intervals (one that
	// stops and starts while its row lives). A resource that sets none of them is charged as before,
	// and serializes as before: all three are omitted when unset.
	//
	// ChargeFrom is the start of the running interval this resource is charged for: a minute or hour
	// charge counts from it (cut to the unit) when it is later than the bill item's watermark, so the
	// idle time between two intervals is never counted.
	ChargeFrom *time.Time `json:"chargeFrom,omitempty"`
	// VariableRate says the rate changes while the resource lives (a size that scales): its bill item
	// has no money cap on minute and hour charges. The unit limit still holds, and a month rule is
	// capped as for any resource.
	VariableRate bool `json:"variableRate,omitempty"`
	// EarlierInterval marks a closed interval [ChargeFrom, DeletedAt] that ended before the one the
	// same resource reports after it. It is rated on minute charges only.
	EarlierInterval bool `json:"earlierInterval,omitempty"`
	// Unobserved are times that are written off, because the resource's state was not known or it held nothing: a charge
	// leaves out each minute or hour after the watermark that ended in one.
	Unobserved []Interval `json:"unobserved,omitempty"`
	// Past are the values the resource had before each of its last changes, oldest first. A minute or hour charge bills
	// the units before a change that no charge has closed yet at the values of that time, and the rest at Values. A month
	// charge does not read them.
	Past []PastValues `json:"past,omitempty"`
}

// PastValues are the values a resource had up to Until, on top of its Values: only those that can change are in it. The
// minute or hour Until is in counts at the values after it.
type PastValues struct {
	Until  time.Time      `json:"until"`
	Values map[string]any `json:"values"`
}

// Interval is the time after From and before To.
type Interval struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Covers reports whether t is in the interval.
func (i Interval) Covers(t time.Time) bool { return t.After(i.From) && t.Before(i.To) }

// BillingResourceType declares the attributes (name→type) of a resource type. The rating engine
// resolves every priced/filtered attribute against this schema, so an attribute that is absent here
// aborts the charge rather than rating as zero.
type BillingResourceType struct {
	ResourceType string              `json:"resourceType"`
	Attributes   []ResourceAttribute `json:"attributes"`
}

// ResourceAttribute is one declared attribute. IsUsage is a pointer because the nil-vs-false
// distinction is meaningful to the engine (skipCurrentPrice).
type ResourceAttribute struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	IsUsage *bool  `json:"isUsage,omitempty"`
}

// BillingContext carries the per-time-unit charge limits (from
// billingConfiguration.settings.timeUnitLimits); nil/absent → the rating side's defaults.
type BillingContext struct {
	TimeUnitLimits map[string]int `json:"timeUnitLimits,omitempty"`
	// CycleStart is the billing cycle the resolution is for, which is the month before the clock's on
	// the pass closing a month. Zero means the clock's month. Local to the resolution side.
	CycleStart time.Time `json:"-"`
	// At is the moment the pass closes, which may be hours ago when it runs late: a resource that remembers its sizes is
	// rated at the one it had then. Zero means now. Local to the resolution side.
	At time.Time `json:"-"`
}

// NewDecoder returns a JSON decoder configured for this contract (UseNumber). Prefer it over
// json.NewDecoder for anything carrying a BillingResource.
func NewDecoder(r io.Reader) *json.Decoder {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	return dec
}

// UnmarshalResources decodes a JSON array of billing resources, preserving numeric literals
// exactly (see the package doc).
func UnmarshalResources(data []byte) ([]*BillingResource, error) {
	var out []*BillingResource
	if err := NewDecoder(bytes.NewReader(data)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// UnmarshalResourceTypes decodes a JSON array of resource-type schemas (the catalog).
func UnmarshalResourceTypes(data []byte) ([]*BillingResourceType, error) {
	var out []*BillingResourceType
	if err := NewDecoder(bytes.NewReader(data)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
