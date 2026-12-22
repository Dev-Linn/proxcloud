package billingresource

import (
	"context"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// ServerProvider yields up
// to two BillingResources for a SERVER — "instance" (compute attributes from the cloud data) and
// "instance_traffic" (the month's network traffic from UsageMetrics). notEligibleForBilling
// gating + the admin-configured per-attribute types are deferred.
type ServerProvider struct {
	usage *metrics.Repo
	now   func() time.Time
}

func NewServerProvider(usage *metrics.Repo) *ServerProvider {
	return &ServerProvider{usage: usage, now: func() time.Time { return time.Now().UTC() }}
}

func (p *ServerProvider) Type() string { return cloud.TypeServer }

// serverNotEligibleStatuses: a server in one of these
// statuses (the API's status vocabulary, see pve.MapVMStatus) is excluded from billing (DELETED/ERROR/UNKNOWN/BUILD).
var serverNotEligibleStatuses = map[string]bool{"DELETED": true, "ERROR": true, "UNKNOWN": true, "BUILD": true}

// serverWrittenOffStatuses are the not-eligible statuses whose time is never billed, not even later.
var serverWrittenOffStatuses = map[string]bool{"DELETED": true, "ERROR": true, "UNKNOWN": true}

func (p *ServerProvider) GetBillingInformation(ctx context.Context, bc billingapi.BillingContext, cr *cloud.CloudResource) ([]*billingapi.BillingResource, error) {
	out := []*billingapi.BillingResource{}
	if cr.Type == cloud.TypeServerAddon { // an ended snapshot or protection: its own line, nothing of the server's
		addon := *cr
		addon.ID = str(cr.Data[cloud.DataAddonOf])
		if pr := protectionBR(&addon); pr != nil {
			out = append(out, pr)
		}
		return append(out, snapshotBRs(&addon)...), nil
	}
	if cr.PendingCreate() {
		return out, nil // no server yet: billing starts when it exists (its row's info.createdAt), as before the create job
	}
	notEligible := false
	if server, ok := mapAt(cr.Data, "server"); ok {
		notEligible = serverNotEligibleStatuses[str(server["status"])]
	}
	if pr := protectionBR(cr); pr != nil {
		out = append(out, pr)
	}
	out = append(out, snapshotBRs(cr)...)
	if inst := p.instanceBR(cr, notEligible); inst != nil {
		out = append(out, inst)
	}
	// Only create the traffic resource when the server is eligible.
	if !notEligible {
		tr, err := p.trafficBR(ctx, bc, cr)
		if err != nil {
			return nil, err
		}
		if tr != nil {
			out = append(out, tr)
		}
	}
	return out, nil
}

// instanceBR builds the "instance" resource from the server's flavor/data.
// nil when the cloud data has no server.
func (p *ServerProvider) instanceBR(cr *cloud.CloudResource, notEligible bool) *billingapi.BillingResource {
	server, ok := mapAt(cr.Data, "server")
	if !ok {
		return nil
	}
	flavor, _ := mapAt(server, "flavor")
	rootDisk := flavor["disk"]
	if cloud.ServerIsVolumeBacked(cr.Data) {
		// A volume-backed server does not consume the flavor's local root disk.
		// Its root disk is synced and rated as a VOLUME resource instead.
		rootDisk = 0
	}
	values := map[string]any{
		"instance_type":     str(cr.Data["flavorName"]),
		"ram_mb":            flavor["ram"],
		"vcpus":             flavor["vcpus"],
		"root_disk_gb":      rootDisk,
		"display_name":      server["name"],
		"host":              server["host"],
		"status":            server["status"],
		"is_bareMetal":      false,
		"availability_zone": server["availabilityZone"],
	}
	// GPU pricing dimension: model alias + device count from the flavor's extra specs
	// (rules filter on gpu_model and price gpu_count). Zero/"" for non-GPU flavors.
	gpuModel, gpuCount := cloud.GPUFromFlavor(flavor["extra_specs"])
	values["gpu_model"] = gpuModel
	values["gpu_count"] = gpuCount
	if img, ok := mapAt(server, "image"); ok {
		values["image"] = img["id"]
	}
	if ramMB, ok := toDec(flavor["ram"]); ok {
		values["ram_gb"] = ramMB.DivRound(decimal.NewFromInt(1024), 2)
	}
	return &billingapi.BillingResource{
		ResourceID:            cr.ID,
		ProjectID:             cr.ProjectID,
		ResourceType:          "instance",
		Values:                values,
		BillingResourceType:   instanceType(),
		NotEligibleForBilling: notEligible,
		// BUILD is the one state billed back once the server is up (it is the server's own creation). Time in
		// ERROR or UNKNOWN is not the customer's: it is written off, the watermark moving with each pass, so a
		// server that recovers is charged from then and not for the time it was broken.
		SkipInterval: serverWrittenOffStatuses[str(server["status"])],
	}
}

// protectionBR bills the Protected add-on: the replica's space, from the first successful sync until it is disabled.
// A VM still on its first sync has nothing to fail over to yet, so it costs nothing. Neither does one on shared storage:
// there is no replica to rate. Each protection is its own line starting at its first sync: one line per server would start
// at the server's creation (a bill item's first watermark) and charge that gap, and again the gap between a disable and the
// next enable. cloud.ServerAddons leaves out one whose first sync is not done; the state is not asked beyond that, for one
// that reads as syncing again (its HA resource is gone) can end that way.
func protectionBR(cr *cloud.CloudResource) *billingapi.BillingResource {
	server, _ := mapAt(cr.Data, "server")
	for _, a := range cloud.ServerAddons(cr.Data) {
		if a.Kind != cloud.AddonProtection {
			continue
		}
		return &billingapi.BillingResource{
			ResourceID:   fmt.Sprintf("server_protection-%s-%d", cr.ID, a.Started.Unix()),
			ProjectID:    cr.ProjectID,
			ResourceType: "server_protection",
			Values: map[string]any{
				"display_name": server["name"],
				"size_gb":      numOf(a.Value["diskGb"]),
				"state":        str(a.Value["state"]),
			},
			BillingResourceType: serverProtectionType(),
			CreatedAt:           &a.Started,
		}
	}
	return nil
}

// snapshotBRs bills each disk snapshot of a server as its own line, from the moment it was taken: one line per
// server would start at the server's creation (a bill item's first watermark) and charge the gap whenever the last
// snapshot went and a new one came. size_gb is the VM's provisioned disks, not the blocks the snapshot pins: Proxmox
// reports no per-snapshot usage (pve.StampSnapshots).
func snapshotBRs(cr *cloud.CloudResource) []*billingapi.BillingResource {
	server, _ := mapAt(cr.Data, "server")
	var out []*billingapi.BillingResource
	for _, a := range cloud.ServerAddons(cr.Data) {
		if a.Kind != cloud.AddonSnapshots {
			continue
		}
		from := a.BilledFrom(cr.CreatedAt)
		out = append(out, &billingapi.BillingResource{
			ResourceID:   fmt.Sprintf("server_snapshot-%s-%s-%d", cr.ID, a.Name, a.Started.Unix()),
			ProjectID:    cr.ProjectID,
			ResourceType: "server_snapshot",
			Values: map[string]any{
				"display_name": fmt.Sprintf("%v / %s", server["name"], a.Name),
				"size_gb":      numOf(a.Value["diskGb"]),
			},
			BillingResourceType: serverSnapshotType(),
			CreatedAt:           &from,
		})
	}
	return out
}

func serverSnapshotType() *billingapi.BillingResourceType {
	return &billingapi.BillingResourceType{ResourceType: "server_snapshot", Attributes: []billingapi.ResourceAttribute{
		{Name: "display_name", Type: "string"}, {Name: "size_gb", Type: "number"},
	}}
}

func serverProtectionType() *billingapi.BillingResourceType {
	return &billingapi.BillingResourceType{ResourceType: "server_protection", Attributes: []billingapi.ResourceAttribute{
		{Name: "display_name", Type: "string"}, {Name: "size_gb", Type: "number"}, {Name: "state", Type: "string"},
	}}
}

// trafficBR builds the "instance_traffic" resource from the month's UsageMetrics.
// nil when no metrics exist for the current cycle.
func (p *ServerProvider) trafficBR(ctx context.Context, bc billingapi.BillingContext, cr *cloud.CloudResource) (*billingapi.BillingResource, error) {
	cycleStart := bc.CycleStart
	if cycleStart.IsZero() {
		cycleStart = firstDayOfCurrentMonth(p.now())
	}
	m, err := p.usage.FindForCurrentMonth(ctx, cr.ID, cycleStart)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Details == nil {
		return nil, nil
	}
	d := m.Details
	dn := str(cr.ExternalID)
	if server, ok := mapAt(cr.Data, "server"); ok {
		if n := str(server["name"]); n != "" {
			dn = n
		}
	}
	values := map[string]any{
		"incoming_private_traffic_mb": d.IncomingPrivateTrafficMb,
		"outgoing_private_traffic_mb": d.OutgoingPrivateTrafficMb,
		"incoming_public_traffic_mb":  d.IncomingPublicTrafficMb,
		"outgoing_public_traffic_mb":  d.OutgoingPublicTrafficMb,
		"total_public_traffic_mb":     d.TotalPublicTrafficMb,
		"total_private_traffic_mb":    d.TotalPrivateTrafficMb,
		"total_traffic_mb":            d.TotalTrafficMb,
		"display_name":                dn,
	}
	return &billingapi.BillingResource{
		ResourceID:          fmt.Sprintf("instance_traffic-%s", cr.ID),
		ProjectID:           cr.ProjectID,
		ResourceType:        "instance_traffic",
		Values:              values,
		BillingResourceType: instanceTrafficType(),
	}, nil
}

func instanceType() *billingapi.BillingResourceType {
	num := func(n string) billingapi.ResourceAttribute {
		return billingapi.ResourceAttribute{Name: n, Type: "number"}
	}
	s := func(n string) billingapi.ResourceAttribute {
		return billingapi.ResourceAttribute{Name: n, Type: "string"}
	}
	return &billingapi.BillingResourceType{ResourceType: "instance", Attributes: []billingapi.ResourceAttribute{
		s("instance_type"), num("ram_mb"), num("ram_gb"), num("vcpus"), num("root_disk_gb"),
		num("gpu_count"), s("gpu_model"),
		s("display_name"), s("host"), s("status"), s("image"),
		{Name: "is_bareMetal", Type: "boolean"}, s("availability_zone"),
	}}
}

func instanceTrafficType() *billingapi.BillingResourceType {
	yes := true
	usage := func(n string) billingapi.ResourceAttribute {
		return billingapi.ResourceAttribute{Name: n, Type: "number", IsUsage: &yes}
	}
	return &billingapi.BillingResourceType{ResourceType: "instance_traffic", Attributes: []billingapi.ResourceAttribute{
		usage("incoming_private_traffic_mb"), usage("outgoing_private_traffic_mb"),
		usage("incoming_public_traffic_mb"), usage("outgoing_public_traffic_mb"),
		usage("total_public_traffic_mb"), usage("total_private_traffic_mb"), usage("total_traffic_mb"),
		{Name: "display_name", Type: "string"},
	}}
}

func firstDayOfCurrentMonth(now time.Time) time.Time {
	y, m, _ := now.UTC().Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
}

func mapAt(m map[string]any, key string) (map[string]any, bool) {
	if m == nil {
		return nil, false
	}
	sub, ok := m[key].(map[string]any)
	return sub, ok
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func toDec(v any) (decimal.Decimal, bool) {
	switch n := v.(type) {
	case int:
		return decimal.NewFromInt(int64(n)), true
	case int32:
		return decimal.NewFromInt(int64(n)), true
	case int64:
		return decimal.NewFromInt(n), true
	case float64:
		return decimal.NewFromFloat(n), true
	case decimal.Decimal:
		return n, true
	default:
		return decimal.Zero, false
	}
}
