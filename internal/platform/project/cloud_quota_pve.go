package project

// cloud_quota_pve.go — platform-side resource quota for Proxmox projects (PVE has
// no quota machinery at all). Keys: externalservice.PVEQuotaKeys (servers, vcpus,
// ramMb, diskGb, networks, floatingIps) + the shared "gpu" map.
//
// Which limits apply (pveQuotaLimits): the project's own quota when an admin set one, else
// the provider default (config.provisioning.quota) as it is at the check — nothing is
// copied onto the project at bootstrap, so a change of the default applies to every
// project without its own quota at once. Unlimited only when neither is set; inside a
// non-empty quota an absent key is unlimited. A usage read that fails blocks the create (503) — never a silent
// pass.
//
// The security group limits (externalservice.SecurityGroupQuotaKeys) share the document and follow none of that: each
// key is resolved by itself and has a built-in number (securityGroupLimited).

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// pveQuotaDemand is what one create/resize adds (or, as usage, what is in use).
type pveQuotaDemand struct {
	VCPUs    int
	RAMMb    int
	Servers  int
	Networks int
	DiskGb   int
	// FloatingIPs counts public-NIC addresses (pvePublicIp rows, not cache rows).
	FloatingIPs int
}

func errQuotaUsageUnavailable() *httpx.HTTPError {
	return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
		"Quota usage is temporarily unavailable, please try again")
}

// pveQuotaLimits is the quota that applies to proj on es (see the file comment).
// The sandbox keys (externalservice.SandboxQuotaKeys) and the security group limits
// (externalservice.SecurityGroupQuotaKeys) share the document but are not a Proxmox quota: a project that holds only
// those still gets the provider default.
func pveQuotaLimits(proj *Project, es *externalservice.ExternalService) map[string]any {
	if hasPVEQuota(proj.Quota) {
		return proj.Quota
	}
	return es.PVEDefaultQuota()
}

// hasPVEQuota reports whether q holds any key other than the sandbox ones and the security group limits.
func hasPVEQuota(q map[string]any) bool {
	for k := range q {
		if !slices.Contains(externalservice.SandboxQuotaKeys, k) && !slices.Contains(externalservice.SecurityGroupQuotaKeys, k) {
			return true
		}
	}
	return false
}

// enforcePVEQuota gates a demand against the project's limits using the cached rows
// as usage (DELETED rows are already excluded from the cache).
func (h *Handler) enforcePVEQuota(ctx context.Context, proj *Project, es *externalservice.ExternalService, d pveQuotaDemand) *httpx.HTTPError {
	return checkPVEQuota(pveQuotaLimits(proj, es), d,
		func() (pveQuotaDemand, error) { return h.pveQuotaUsage(ctx, proj.ID, es.ID) },
		func() (int, error) {
			if h.publicIPs == nil {
				return 0, nil
			}
			n, err := h.publicIPs.CountForProject(ctx, es.ID, proj.ID)
			return int(n), err
		})
}

// securityGroupLimited runs write, a tenant's Proxmox write into the firewall file every project shares, if the
// project stays within its limit for key (one of externalservice.SecurityGroupQuotaKeys). The count is read from
// Proxmox under the project's lock, which is held until write returns: counted from the cache rows, or without the
// lock, parallel adds would each see room. add is what write adds: 1 for a new group or rule, 0 for the edit of a
// rule, which is allowed at the limit and refused above it (an edit adds the new rule before it deletes the old one,
// and keeps both when the delete loses a race). addTo is the group a rule goes into.
//
// Only the tenant's handlers come here. The platform makes groups through pve.Service itself (a project's default
// group, a cluster's), and is never refused.
//
// refused is the answer when nothing was written (409 over the limit; 503 when the count or the lock could not be
// had); err is write's own.
func (h *Handler) securityGroupLimited(ctx context.Context, proj *Project, es *externalservice.ExternalService, ps *pve.Service, key, addTo string, add int, write func() error) (refused *httpx.HTTPError, err error) {
	_, lockErr := h.cloud.DB().WithAdvisoryLock(ctx, "security-group-limit:"+es.ID+":"+proj.ID, false, func() error {
		groups, rules, uerr := ps.SecurityGroupUsage(ctx, proj.ID, addTo, key == "securityGroupRules")
		if uerr != nil {
			refused = errQuotaUsageUnavailable()
			return nil
		}
		used := groups
		if key == "securityGroupRules" {
			used = rules
		}
		if limit := es.SecurityGroupLimit(proj.Quota, key); used+add > limit {
			msg := fmt.Sprintf("Quota exceeded for %s: %d in use, %d requested, limit %d", key, used, add, limit)
			if add == 0 {
				msg = fmt.Sprintf("Quota exceeded for %s: %d in use, limit %d. Delete a rule before editing one", key, used, limit)
			}
			refused = httpx.NewError(http.StatusConflict, http.StatusConflict, msg)
			return nil
		}
		err = write()
		return nil
	})
	if lockErr != nil {
		return errQuotaUsageUnavailable(), nil
	}
	return refused, err
}

// sgNameMax and sgDescriptionMax bound the tenant's text that ends in a comment of the shared firewall file.
const (
	sgNameMax        = 64
	sgDescriptionMax = 255
)

// sgText refuses tenant text that could not stay one comment of the shared firewall file: over-long, or with a
// control character or a line or paragraph separator in it.
func sgText(field, s string, limit int) *httpx.HTTPError {
	if utf8.RuneCountInString(s) > limit || strings.ContainsFunc(s, unicode.IsControl) || strings.ContainsAny(s, "\u2028\u2029") {
		return httpx.BadRequest(fmt.Sprintf("%s must be one line of at most %d characters, without control characters", field, limit))
	}
	return nil
}

// byKey maps the demand onto the quota keys.
func (d pveQuotaDemand) byKey() map[string]int {
	return map[string]int{"servers": d.Servers, "vcpus": d.VCPUs, "ramMb": d.RAMMb,
		"diskGb": d.DiskGb, "networks": d.Networks, "floatingIps": d.FloatingIPs}
}

// pveQuotaAsks reports whether d asks for something that limits holds a key for.
func pveQuotaAsks(limits map[string]any, d pveQuotaDemand) bool {
	for key, n := range d.byKey() {
		if _, limited := limits[key]; limited && n > 0 {
			return true
		}
	}
	return false
}

// checkPVEQuota is the gate itself. usage (cached rows) and floatingUsed (pvePublicIp
// rows) are only read when a limited key is actually requested; a read error fails
// closed.
func checkPVEQuota(limits map[string]any, d pveQuotaDemand, usage func() (pveQuotaDemand, error), floatingUsed func() (int, error)) *httpx.HTTPError {
	want := d.byKey()
	var used map[string]int
	for _, key := range externalservice.PVEQuotaKeys {
		raw, limited := limits[key]
		if !limited || want[key] <= 0 {
			continue
		}
		var n int
		if key == "floatingIps" {
			var err error
			if n, err = floatingUsed(); err != nil {
				return errQuotaUsageUnavailable()
			}
		} else {
			if used == nil {
				u, err := usage()
				if err != nil {
					return errQuotaUsageUnavailable()
				}
				used = u.byKey()
			}
			n = used[key]
		}
		if lim := intAny(raw); n+want[key] > lim {
			return httpx.NewError(http.StatusConflict, http.StatusConflict,
				fmt.Sprintf("Quota exceeded for %s: %d in use, %d requested, limit %d", key, n, want[key], lim))
		}
	}
	return nil
}

// pveQuotaUsage sums the project's cached rows on one provider, and what its servers that are still being built
// hold: their rows do not exist yet (cloud_quota_reserve_pve.go). The room its autoscaled clusters may still grow into
// counts too (kamajiReserve).
func (h *Handler) pveQuotaUsage(ctx context.Context, projectID, svcID string) (pveQuotaDemand, error) {
	held, rows, err := h.pveHeldAndRows(ctx, projectID, svcID)
	if err != nil {
		return pveQuotaDemand{}, err
	}
	u, err := h.pveQuotaUsageOf(ctx, projectID, svcID, held, rows)
	if err != nil {
		return pveQuotaDemand{}, err
	}
	reserve, err := h.kamajiReserve(ctx, projectID, svcID, rows)
	return pveUsageWithGap(u, reserve), err
}

// pveHeldAndRows reads the project's reservations on one provider and then its rows. In this order: a server or a cluster
// that is made gives its hold back once its row is there, and an edit of a cluster once its values are written, which are
// read last, or under the place lock (kamajiReadOnce). Read the other way round, one that is finished in between would be
// in neither.
func (h *Handler) pveHeldAndRows(ctx context.Context, projectID, svcID string) (held pveQuotaDemand, rows []cloud.CloudResource, err error) {
	if held, _, err = h.pveReserved(ctx, projectID, svcID); err == nil {
		rows, err = h.cloud.FindAllByProjectID(ctx, projectID)
	}
	return held, rows, err
}

// pveQuotaUsageOf is pveQuotaUsage over what the caller has read (pveHeldAndRows), for a check that takes something else from that read.
// It leaves the clusters' room to grow out: the checks of a cluster come here, and add their siblings' themselves.
func (h *Handler) pveQuotaUsageOf(ctx context.Context, projectID, svcID string, held pveQuotaDemand, rows []cloud.CloudResource) (pveQuotaDemand, error) {
	u := pveUsageOf(rows, svcID)
	// A cluster's volume has its row at the next sync, and is in the CSI gateway's registry from its check on.
	// ponytail: the larger of the two sums; disks from before the gateway that no registry row names yet, next to new ones
	// without a row, count for less by the smaller sum until the sync.
	if h.csiGW != nil && h.csiGW.Reg != nil {
		n, err := h.csiGW.Reg.ProjectBytes(ctx, projectID, svcID)
		if err != nil {
			return pveQuotaDemand{}, err
		}
		cached := pveUsageOf(slices.DeleteFunc(slices.Clone(rows), func(r cloud.CloudResource) bool { return pve.CSIClusterOf(r.Data) == "" }), svcID)
		u.DiskGb += max(0, gibUp(n)-cached.DiskGb)
	}
	u.VCPUs, u.RAMMb, u.DiskGb, u.Servers = u.VCPUs+held.VCPUs, u.RAMMb+held.RAMMb, u.DiskGb+held.DiskGb, u.Servers+held.Servers
	return u, nil
}

// pveUsageOf sums the rows of one provider. The disk of a server without a VOLUME row counts from the server's own row:
// the rows of the disks come from a read of Proxmox after the create, which fails while Proxmox still lists the server
// under its build name, and then wait for the next sync.
func pveUsageOf(rows []cloud.CloudResource, svcID string) pveQuotaDemand {
	var u pveQuotaDemand
	listed := map[string]bool{} // the servers whose disks have rows, by vmid
	for i := range rows {
		if vol, ok := rows[i].Data["volume"].(map[string]any); ok && rows[i].ServiceID == svcID && rows[i].Type == cloud.TypeVolume {
			listed[strconv.Itoa(intAny(vol["vmid"]))] = true
		}
	}
	for i := range rows {
		// A server still being built is held by its reservation, and one whose create failed holds nothing.
		if rows[i].ServiceID != svcID || rows[i].PendingCreate() {
			continue
		}
		switch rows[i].Type {
		case cloud.TypeServer:
			u.Servers++
			if srv, ok := rows[i].Data["server"].(map[string]any); ok {
				if fl, ok := srv["flavor"].(map[string]any); ok {
					u.VCPUs += intAny(fl["vcpus"])
					u.RAMMb += intAny(fl["ram"])
					if !listed[rows[i].ExternalID] {
						u.DiskGb += intAny(fl["disk"])
					}
				}
			}
		case cloud.TypeNetwork:
			u.Networks++
		case cloud.TypeVolume:
			if vol, ok := rows[i].Data["volume"].(map[string]any); ok {
				u.DiskGb += intAny(vol["size"])
			}
		case cloud.TypeImage:
			// A project template is a disk on the provider's storage. Its size is in bytes.
			if img, ok := rows[i].Data["image"].(map[string]any); ok {
				u.DiskGb += gibUp(int64(intAny(img["size"])))
			}
		}
	}
	return u
}

// CSIDiskQuota gates disk the CSI gateway is about to create or grow for a tenant cluster's volume, against the
// project's diskGb. The gateway's registry is not in the cache, so csiUsed adds its volumes to the cached usage. What a
// server create or a cluster edit holds counts too, and the check runs under the lock they check and hold under: ctx is
// the transaction the gateway writes the volume in, so the lock lasts until that write is there for the next check.
func (h *Handler) CSIDiskQuota(ctx context.Context, projectID, serviceID string, addGiB int, csiUsed func() (int, error)) error {
	proj, err := h.svc.GetProjectByID(ctx, projectID)
	if err != nil {
		return err
	}
	es, err := h.esSvc.Get(ctx, serviceID)
	if err != nil {
		return err
	}
	usage := func() (pveQuotaDemand, error) {
		if h.pveReservations != nil {
			// In a transaction a read of a missing table fails for good, so it is made first (holdPVEQuota).
			if !h.pveReservations.ready.Load() {
				for _, c := range []*pgdoc.Store{h.pveReservations.col, kamajiScaled(h.cloud.DB())} {
					if err := c.Ensure(ctx); err != nil {
						return pveQuotaDemand{}, err
					}
				}
			}
			if err := h.pveReservations.col.DB().LockXact(ctx, pveQuotaLock(es.ID, proj.ID)); err != nil {
				return pveQuotaDemand{}, err
			}
		}
		held, rows, err := h.pveHeldAndRows(ctx, proj.ID, es.ID)
		if err != nil {
			return pveQuotaDemand{}, err
		}
		// The registry counts the cluster disks itself, creating and just-grown ones too: not their cached rows again.
		rows = slices.DeleteFunc(rows, func(r cloud.CloudResource) bool { return pve.CSIClusterOf(r.Data) != "" })
		reserve, err := h.kamajiReserve(ctx, proj.ID, es.ID, rows)
		if err != nil {
			return pveQuotaDemand{}, err
		}
		u := pveUsageWithGap(pveUsageWithGap(pveUsageOf(rows, es.ID), held), reserve)
		n, err := csiUsed()
		u.DiskGb += n
		return u, err
	}
	if herr := checkPVEQuota(pveQuotaLimits(proj, es), pveQuotaDemand{DiskGb: addGiB}, usage, func() (int, error) { return 0, nil }); herr != nil {
		return herr
	}
	return nil
}

// csiVolumeGuard refuses a portal write on a tenant cluster's disk: the cluster owns it, through its PersistentVolume.
func csiVolumeGuard(cr *cloud.CloudResource) *httpx.HTTPError {
	if id := pve.CSIClusterOf(cr.Data); id != "" {
		return httpx.NewError(http.StatusConflict, http.StatusConflict,
			"This volume belongs to Kubernetes cluster "+id+". Manage it through its PersistentVolumeClaim")
	}
	return nil
}
