package billingresource

import (
	"context"
	"math"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// BucketProvider maps a BUCKET (RGW or RustFS) → a "bucket" BillingResource.
// The sync caches each bucket FLAT (bucketName/sizeInBytes/objectCount — providers.BucketProvider),
// so the billable quantity is the stored size: `size_gb` is ceil'd to a whole GB so a rule priced
// per-GB (like the volume rule) charges at least one unit for any non-empty bucket, and
// `existence` pricing keeps working for a flat per-bucket fee.
//
// BILL-BASIS: a rule picks what it bills through its attribute: `size_gb` = used (the default in the seed),
// `quota_gb` = the allocated quota, or the used size for a bucket that has no quota.
//
// The size changes while the bucket lives, so its rate is variable (no money cap that a bucket which shrank would be
// frozen at), and the hours before the portal saw a change are billed at what it had then (data.pastUsage).
type BucketProvider struct{}

func NewBucketProvider() *BucketProvider { return &BucketProvider{} }

func (p *BucketProvider) Type() string { return cloud.TypeBucket }

func (p *BucketProvider) GetBillingInformation(_ context.Context, _ billingapi.BillingContext, cr *cloud.CloudResource) ([]*billingapi.BillingResource, error) {
	name := str(cr.Data["bucketName"])
	if name == "" {
		name = cr.ExternalID
	}
	values := bucketUsage(cr.Data)
	values["display_name"] = name
	var past []billingapi.PastValues
	changes, _ := cr.Data["pastUsage"].([]any)
	for _, c := range changes {
		was, _ := c.(map[string]any)
		if until, err := time.Parse(time.RFC3339, str(was["until"])); err == nil {
			past = append(past, billingapi.PastValues{Until: until, Values: bucketUsage(was)})
		}
	}
	return []*billingapi.BillingResource{{
		ResourceID:          cr.ID,
		ProjectID:           cr.ProjectID,
		ResourceType:        "bucket",
		Values:              values,
		BillingResourceType: bucketType(),
		VariableRate:        true,
		Past:                past,
	}}, nil
}

// bucketUsage are the priced numbers of a bucket's row, or of one entry of its pastUsage.
func bucketUsage(d map[string]any) map[string]any {
	return map[string]any{
		"size_gb":      sizeGB(d["sizeInBytes"]),
		"quota_gb":     quotaGB(d["quotaBytes"], d["sizeInBytes"]),
		"object_count": numOf(d["objectCount"]),
	}
}

func bucketType() *billingapi.BillingResourceType {
	n := func(nm string) billingapi.ResourceAttribute {
		return billingapi.ResourceAttribute{Name: nm, Type: "number"}
	}
	return &billingapi.BillingResourceType{ResourceType: "bucket", Attributes: []billingapi.ResourceAttribute{
		{Name: "display_name", Type: "string"}, n("size_gb"), n("quota_gb"), n("object_count"),
	}}
}

// sizeGB converts a stored byte count to whole GB, rounding UP (min 1 for any non-empty bucket).
func sizeGB(v any) float64 {
	b := numOf(v)
	if b <= 0 {
		return 0
	}
	return math.Ceil(b / (1024 * 1024 * 1024))
}

// quotaGB is the allocated size in whole GB, falling back to the used size when no quota is set.
func quotaGB(quota, used any) float64 {
	if g := sizeGB(quota); g > 0 {
		return g
	}
	return sizeGB(used)
}

// numOf reads a numeric doc value (JSON round-trips numbers as float64; bson may keep ints).
func numOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}
