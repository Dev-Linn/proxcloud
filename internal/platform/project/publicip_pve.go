package project

// publicip_pve.go — public-IP IPAM for Proxmox public NICs. Each provider public
// network carries an IPv4 pool (config.network.publicNetworks[].cidr/gateway/
// ranges/exclude); attaching a public NIC takes one free address from it, the
// VM's ipfilter pins the NIC to that /32, and detach / server delete / project
// teardown give it back.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// publicNIC is the NIC a public network plugs as (net0 sits on a project vnet).
const publicNIC = "net1"

// PublicIP is one allocated address (collection pvePublicIp). ServerID is the
// VM's cloud-resource ExternalID (the vmid). Rows on nic net0 are the fixed tenant
// addresses of vnets without DHCP (NetworkID = the vnet).
type PublicIP struct {
	ID        string `json:"id"`
	ServiceID string `json:"serviceId"`
	NetworkID string `json:"networkId"`
	IP        string `json:"ip"`
	Prefix    int    `json:"prefix"`
	ProjectID string `json:"projectId"`
	ServerID  string `json:"serverId"`
	NIC       string `json:"nic"`
	// BeforeRow: taken while its VM was still being built (a load balancer's), so a row younger than this
	// allocation says nothing about the vmid being reused.
	BeforeRow bool       `json:"beforeRow,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

// PublicIPRepo persists the allocations. _id = serviceId/networkId/ip, so the
// primary key is the race guard: two attaches that pick the same free address
// collide on insert and the loser picks again.
type PublicIPRepo struct {
	col *pgdoc.Store
	// guard wraps every release of a public or cluster address: it may refuse to let the address go (file share exports).
	guard func(ctx context.Context, projectID string, rows []PublicIP, release func() error) error
	// leave runs before private addresses go back to the pool: it takes them out of the member sets of the project's
	// security groups (pve/memberset.go). An error keeps the rows, so the address is not handed to another server
	// while a rule would still let it in as the old one.
	leave func(ctx context.Context, serviceID, projectID string, ips []string) error
}

func NewPublicIPRepo(db *pgdoc.DB) *PublicIPRepo { return &PublicIPRepo{col: db.C("pvePublicIp")} }

// SetPublicIPs wires the public-IP store (nil = public NICs cannot attach).
func (h *Handler) SetPublicIPs(r *PublicIPRepo) {
	h.publicIPs = r
	if r != nil {
		r.guard = h.guardAddressRelease
		r.leave = h.leaveMemberSets
	}
}

// leaveMemberSets is PublicIPRepo.leave over the project's Proxmox provider. A provider that is gone has no sets.
func (h *Handler) leaveMemberSets(ctx context.Context, serviceID, projectID string, ips []string) error {
	if h.pveFor == nil {
		return nil
	}
	es, err := h.esSvc.Get(ctx, serviceID)
	if errors.Is(err, externalservice.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	ps, err := h.pveFor(es)
	if err != nil {
		return err
	}
	return ps.RemoveMemberAddresses(ctx, projectID, ips)
}

// privateNIC is the NIC of a server's address on its project network, where the platform assigns one.
const privateNIC = "net0"

// leaveSets calls leave for the private addresses among rows: a server's own (net0) and a cluster's reserved ones.
// A public address is never a member of a set.
func (r *PublicIPRepo) leaveSets(ctx context.Context, rows []PublicIP) error {
	if r.leave == nil {
		return nil
	}
	type owner struct{ service, project string }
	byOwner := map[owner][]string{}
	for _, row := range rows {
		if row.NIC == privateNIC || row.NIC == ReservedNIC {
			o := owner{row.ServiceID, row.ProjectID}
			byOwner[o] = append(byOwner[o], row.IP)
		}
	}
	for o, ips := range byOwner {
		if err := r.leave(ctx, o.service, o.project, ips); err != nil {
			return err
		}
	}
	return nil
}

// MemberAddrs is pve.Service.MemberAddrs over the allocation rows of one provider: the address the platform
// assigned to each server's first NIC, and the worker addresses reserved for each cluster. A row's NIC decides, not
// the table: the same table holds the public addresses, and none of those is ever a member.
func MemberAddrs(ips *PublicIPRepo, serviceID string) func(ctx context.Context, projectID string) (pve.MemberAddrs, error) {
	return func(ctx context.Context, projectID string) (pve.MemberAddrs, error) {
		out := pve.MemberAddrs{VM: map[int]string{}, Workers: map[string][]string{}}
		rows, err := ips.ForProject(ctx, serviceID, projectID)
		if err != nil {
			return out, err
		}
		reserved := map[string][]PublicIP{}
		for _, row := range rows {
			if vmid, err := strconv.Atoi(row.ServerID); err == nil && row.NIC == privateNIC {
				out.VM[vmid] = row.IP
			} else if cluster, ok := strings.CutPrefix(row.ServerID, kamajiReservationPrefix); ok {
				reserved[cluster] = append(reserved[cluster], row)
			}
		}
		for cluster, held := range reserved {
			out.Workers[cluster] = kamajiWorkerPart(held)
		}
		return out, nil
	}
}

func (r *PublicIPRepo) find(ctx context.Context, filter pgdoc.M) ([]PublicIP, error) {
	var out []PublicIP
	err := r.col.Find(ctx, filter, &out)
	return out, err
}

// ForServer lists the server's allocations on one service.
func (r *PublicIPRepo) ForServer(ctx context.Context, serviceID, serverID string) ([]PublicIP, error) {
	return r.find(ctx, pgdoc.M{"serviceId": serviceID, "serverId": serverID})
}

// InNetwork lists the allocations on one network (a vnet or a public network).
func (r *PublicIPRepo) InNetwork(ctx context.Context, serviceID, networkID string) ([]PublicIP, error) {
	return r.find(ctx, pgdoc.M{"serviceId": serviceID, "networkId": networkID})
}

// ForProject lists the project's allocations on one service, net0 included.
func (r *PublicIPRepo) ForProject(ctx context.Context, serviceID, projectID string) ([]PublicIP, error) {
	return r.find(ctx, pgdoc.M{"serviceId": serviceID, "projectId": projectID})
}

// LBAddressOwner is the owner of a load balancer pair's public address (its VIP): the balancer, not a VM, since
// the address moves between the two appliances.
func LBAddressOwner(lbID string) string { return lbOwnerPrefix + lbID }

const lbOwnerPrefix = "lb:"

// OwnedByLB: the address is a load balancer pair's VIP. No VM holds it, so no VM inventory can prove it orphaned:
// it goes with the balancer's delete or the project's teardown.
func (p PublicIP) OwnedByLB() bool { return strings.HasPrefix(p.ServerID, lbOwnerPrefix) }

// IsPublic: a public NIC's address, the billed kind. A net0 row is an address on the project's own
// vnet (zones without DHCP) and costs nothing.
func (p PublicIP) IsPublic() bool { return p.NIC == publicNIC }

// FloatingIPRow is the FLOATING_IP row of public allocation a: what lists the address for the tenant and bills it.
// The allocation is the truth and the row is derived from it (platform_derived). The provider sync makes one of
// every public allocation (syncjob's floatingIPProvider), and a cluster's balancer of its own addresses in the pass
// that takes them (lbAddressRows): both make this row, so neither changes the other's. The allocation time is part
// of the row's identity, so an address released and handed to someone else gets a new row and bill item even if no
// sample saw it free.
func FloatingIPRow(a PublicIP, region string) cloud.CloudResource {
	var since int64
	if a.CreatedAt != nil {
		since = a.CreatedAt.Unix()
	}
	return cloud.CloudResource{
		ExternalID: fmt.Sprintf("%s/%s/%d", a.NetworkID, a.IP, since),
		ServiceID:  a.ServiceID,
		ProjectID:  a.ProjectID,
		Region:     region,
		Type:       cloud.TypeFloatingIP,
		CreatedAt:  a.CreatedAt, // bill from the allocation, not from the first sample after it
		Data: map[string]any{"floatingIp": map[string]any{
			"floating_ip_address": a.IP,
			"floating_network_id": a.NetworkID,
			"status":              "ACTIVE",
			"server_id":           a.ServerID,
			"nic":                 a.NIC,
			"platform_derived":    true,
		}},
	}
}

// publicOfProject selects what the floatingIps quota counts: public NICs only, not the net0 addresses
// allocated on the project's own vnets.
func publicOfProject(serviceID, projectID string) pgdoc.M {
	return pgdoc.M{"serviceId": serviceID, "projectId": projectID, "nic": publicNIC}
}

// CountForProject is the floatingIps quota usage.
func (r *PublicIPRepo) CountForProject(ctx context.Context, serviceID, projectID string) (int64, error) {
	return r.col.Count(ctx, publicOfProject(serviceID, projectID))
}

// PublicForProject lists the addresses CountForProject counts, for the tenant who asks which ones they are.
func (r *PublicIPRepo) PublicForProject(ctx context.Context, serviceID, projectID string) ([]PublicIP, error) {
	return r.find(ctx, publicOfProject(serviceID, projectID))
}

// PublicOfService lists the public addresses the servers and balancers of a provider have, whatever its config says now.
func (r *PublicIPRepo) PublicOfService(ctx context.Context, serviceID string) ([]PublicIP, error) {
	return r.find(ctx, pgdoc.M{"serviceId": serviceID, "nic": publicNIC})
}

// stillOffered refuses a public address the provider stopped handing out after pn was read: another cluster may be
// given it as soon as that change is stored (admin's comparison of Proxmox providers reads the allocations). The
// provider's row stays locked until the allocation is stored, so the change comes before or after the two of them.
func (r *PublicIPRepo) stillOffered(ctx context.Context, serviceID, networkID, ip string) error {
	var es externalservice.ExternalService
	found, err := r.col.DB().C("externalService").GetForUpdate(ctx, serviceID, &es)
	if err != nil || !found {
		return err
	}
	for _, pn := range es.PVENetworkConfig().PublicNetworks {
		if pn.ID == networkID && pn.Offers(ip) {
			return nil
		}
	}
	return httpx.NewError(http.StatusConflict, http.StatusConflict,
		fmt.Sprintf("The addresses of public network %s have just been changed. Try again", networkID))
}

// ReleaseNIC frees the address the server holds on one NIC.
func (r *PublicIPRepo) ReleaseNIC(ctx context.Context, serviceID, serverID, nic string) error {
	return r.release(ctx, pgdoc.M{"serviceId": serviceID, "serverId": serverID, "nic": nic})
}

// ReleaseServer frees every address the server holds on the service.
func (r *PublicIPRepo) ReleaseServer(ctx context.Context, serviceID, serverID string) error {
	return r.release(ctx, pgdoc.M{"serviceId": serviceID, "serverId": serverID})
}

// ReleaseServerBefore frees the project's addresses of the server allocated before t. The sweep of unfinished
// servers frees with it what a destroyed VM held: from the destroy on, its vmid may be a new create's, whose
// addresses are younger.
func (r *PublicIPRepo) ReleaseServerBefore(ctx context.Context, serviceID, projectID, serverID string, t time.Time) error {
	return r.release(ctx, pgdoc.M{"serviceId": serviceID, "projectId": projectID, "serverId": serverID, "createdAt": pgdoc.M{"$lt": t}})
}

// purgeClusterRows drops the cluster addresses left on a vnet being deleted. The caller holds the share-access guard:
// going through release here would wait on that same lock.
func (r *PublicIPRepo) purgeClusterRows(ctx context.Context, serviceID, networkID string) error {
	_, err := r.col.DeleteMany(ctx, pgdoc.M{"serviceId": serviceID, "networkId": networkID, "nic": ReservedNIC})
	return err
}

// ReleaseProject frees every address the project holds on the service (teardown).
func (r *PublicIPRepo) ReleaseProject(ctx context.Context, serviceID, projectID string) error {
	return r.release(ctx, pgdoc.M{"serviceId": serviceID, "projectId": projectID})
}

// release frees the matching rows, the one way an address gets back to the pool (ReleaseIfUnchanged is the sampler's,
// for one row). A private address leaves the member sets of its project first (leave). A public or cluster address goes
// through the guard of each project holding one first; a failed guard keeps the row, so the address cannot be
// reallocated. A net0 row has nothing to guard: the export lists the subnet, which network delete guards. Whether a
// cluster address can be on an export takes the project's providers to tell, so the guard decides that.
func (r *PublicIPRepo) release(ctx context.Context, filter pgdoc.M) error {
	del := func() error {
		_, err := r.col.DeleteMany(ctx, filter)
		return err
	}
	if r.guard == nil && r.leave == nil {
		return del()
	}
	rows, err := r.find(ctx, filter)
	if err != nil {
		return err
	}
	if err := r.leaveSets(ctx, rows); err != nil {
		return err
	}
	if r.guard == nil {
		return del()
	}
	guarded := map[string][]PublicIP{}
	for _, row := range rows {
		if row.IsPublic() || row.NIC == ReservedNIC {
			guarded[row.ProjectID] = append(guarded[row.ProjectID], row)
		}
	}
	for projectID, held := range guarded {
		inner := del
		del = func() error { return r.guard(ctx, projectID, held, inner) }
	}
	return del()
}

// Allocate takes a free address from pn's pool for the server's nic.
func (r *PublicIPRepo) Allocate(ctx context.Context, serviceID, projectID, serverID, nic string, pn externalservice.PVEPublicNetwork) (*PublicIP, error) {
	return r.allocate(ctx, serviceID, projectID, serverID, nic, pn, false)
}

// AllocateBeforeRow is Allocate for a public NIC plugged during its VM's build.
func (r *PublicIPRepo) AllocateBeforeRow(ctx context.Context, serviceID, projectID, serverID, nic string, pn externalservice.PVEPublicNetwork) (*PublicIP, error) {
	return r.allocate(ctx, serviceID, projectID, serverID, nic, pn, true)
}

func (r *PublicIPRepo) allocate(ctx context.Context, serviceID, projectID, serverID, nic string, pn externalservice.PVEPublicNetwork, beforeRow bool) (*PublicIP, error) {
	used := func() ([]string, error) {
		rows, err := r.find(ctx, pgdoc.M{"serviceId": serviceID, "networkId": pn.ID})
		ips := make([]string, 0, len(rows))
		for _, row := range rows {
			ips = append(ips, row.IP)
		}
		return ips, err
	}
	now := time.Now().UTC()
	insert := func(ip string, prefix int) (*PublicIP, error) {
		a := &PublicIP{
			ID: serviceID + "/" + pn.ID + "/" + ip, ServiceID: serviceID, NetworkID: pn.ID,
			IP: ip, Prefix: prefix, ProjectID: projectID, ServerID: serverID, NIC: nic, BeforeRow: beforeRow, CreatedAt: &now,
		}
		err := r.col.DB().WithTx(ctx, func(tc context.Context) error {
			if err := r.col.DB().LockXact(tc, allocationLock(serviceID, serverID, nic)); err != nil {
				return err
			}
			if nic == publicNIC {
				if err := r.stillOffered(tc, serviceID, pn.ID, ip); err != nil {
					return err
				}
			}
			_, err := r.col.InsertOne(tc, a)
			return err
		})
		return a, err
	}
	if nic == publicNIC { // in a transaction a missing table is an error, not an empty one
		if err := r.col.DB().C("externalService").Ensure(ctx); err != nil {
			return nil, err
		}
	}
	return allocatePublicIP(pn, used, insert)
}

// Reserve holds n free addresses of pn's pool for owner in one go, taken from the top of the range so
// servers, which take the lowest free one, reach them last. A range address, unlike pickPublicIP's
// result, is not tied to a NIC. Release is ReleaseServer(serviceID, owner).
func (r *PublicIPRepo) Reserve(ctx context.Context, serviceID, projectID, owner string, pn externalservice.PVEPublicNetwork, n int) ([]string, error) {
	rows, err := r.find(ctx, pgdoc.M{"serviceId": serviceID, "networkId": pn.ID})
	if err != nil {
		return nil, err
	}
	taken := make([]string, 0, len(rows))
	for _, row := range rows {
		taken = append(taken, row.IP)
	}
	free, prefix, herr := freeAddresses(pn, taken, n)
	if herr != nil {
		return nil, herr
	}
	now := time.Now().UTC()
	for _, ip := range free {
		a := &PublicIP{
			ID: serviceID + "/" + pn.ID + "/" + ip, ServiceID: serviceID, NetworkID: pn.ID,
			IP: ip, Prefix: prefix, ProjectID: projectID, ServerID: owner, NIC: ReservedNIC, CreatedAt: &now,
		}
		if _, err := r.col.InsertOne(ctx, a); err != nil {
			_ = r.ReleaseServer(context.WithoutCancel(ctx), serviceID, owner)
			if pgdoc.IsDup(err) {
				return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, "Another address change is in progress — retry in a moment")
			}
			return nil, err
		}
	}
	return free, nil
}

// ReservedNIC marks an address held for a cluster: no NIC of any server, so no VM can orphan it.
const ReservedNIC = "reserved"

// freeAddresses returns the n highest free addresses of pn's pool, highest first.
func freeAddresses(pn externalservice.PVEPublicNetwork, used []string, n int) ([]string, int, *httpx.HTTPError) {
	// ponytail: repeated lowest-free picks then keep the top n, O(range*n) on a /24 at most.
	var all []string
	prefix := 0
	taken := append([]string(nil), used...)
	for {
		ip, p, herr := pickPublicIP(pn, taken)
		if herr != nil {
			break
		}
		all, prefix = append(all, ip), p
		taken = append(taken, ip)
	}
	if len(all) < n {
		return nil, 0, httpx.NewError(http.StatusConflict, http.StatusConflict,
			fmt.Sprintf("Network %s has %d free addresses, a cluster needs %d", pn.ID, len(all), n))
	}
	out := make([]string, 0, n)
	for i := len(all) - 1; i >= len(all)-n; i-- {
		out = append(out, all[i])
	}
	return out, prefix, nil
}

// publicIPAllocAttempts bounds the pick-insert loop under insert collisions.
const publicIPAllocAttempts = 5

// allocatePublicIP picks the first free address and inserts it; a duplicate-key
// insert means a concurrent attach took it first, so re-read and pick again.
func allocatePublicIP(pn externalservice.PVEPublicNetwork, used func() ([]string, error), insert func(ip string, prefix int) (*PublicIP, error)) (*PublicIP, error) {
	for i := 0; i < publicIPAllocAttempts; i++ {
		taken, err := used()
		if err != nil {
			return nil, err
		}
		ip, prefix, herr := pickPublicIP(pn, taken)
		if herr != nil {
			return nil, herr
		}
		a, err := insert(ip, prefix)
		if err == nil {
			return a, nil
		}
		if !pgdoc.IsDup(err) {
			return nil, err
		}
	}
	return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, "Another public IP change is in progress — retry in a moment")
}

// pickPublicIP returns the lowest free address of pn's pool and the pool prefix:
// the ranges (or the whole CIDR) minus network/broadcast, gateway, exclude and
// used. IPv4 only.
func pickPublicIP(pn externalservice.PVEPublicNetwork, used []string) (string, int, *httpx.HTTPError) {
	if pn.CIDR == "" {
		return "", 0, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
			fmt.Sprintf("Public network %s has no IP pool configured", pn.ID))
	}
	spans, prefix, ok := pn.Pool()
	if !ok {
		return "", 0, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
			fmt.Sprintf("Public network %s has an invalid IP pool", pn.ID))
	}
	taken := map[uint32]bool{}
	for _, s := range used {
		if ip := net.ParseIP(s).To4(); ip != nil {
			taken[binary.BigEndian.Uint32(ip)] = true
		}
	}
	for _, sp := range spans {
		for n := sp.Lo; ; n++ {
			if !taken[n] {
				return net.IPv4(byte(n>>24), byte(n>>16), byte(n>>8), byte(n)).String(), prefix, nil
			}
			if n == sp.Hi {
				break
			}
		}
	}
	return "", 0, httpx.NewError(http.StatusConflict, http.StatusConflict,
		fmt.Sprintf("Public network %s has no free IP address left", pn.ID))
}
