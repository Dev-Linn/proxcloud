package pve

// write.go — VM lifecycle on one PVE cluster: clone-from-template create, delete,
// power verbs, resize, rename. The platform handler (cloud_writes_pve.go) is the
// HTTP face; everything cloud-touching lives here so it is testable against the
// httptest fake. Every mutation waits its UPID and reads back node-scoped state
// (cluster/resources lags pmxcfs — the read-back-after-wait discipline).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
)

// ServerSpec is the flavor demand of a create/resize (a neutral twin of the
// platform's pveflavor.Flavor — pve must not import platform packages).
type ServerSpec struct {
	Slug           string
	VCPUs          int
	RAMMb          int
	DiskGb         int
	StorageProfile string
	GPUModel       string
	GPUCount       int
}

// CreateServerReq drives CreateServer.
type CreateServerReq struct {
	ProjectID     string
	Region        string
	Name          string
	Spec          ServerSpec
	TemplateVMID  int
	TemplateNode  string
	ImageSlug     string
	TargetNode    string   // scheduler pick; "" = template's node
	Storage       string   // full-clone target storage; "" = template's
	Bridge        string   // net0 override ("" = keep the template's NIC as cloned)
	SSHKeys       string   // authorized_keys content (cloud-init)
	Password      string   // cloud-init user password
	RootDiskGiB   int      // ≥ template disk; 0 = flavor DiskGb
	GPUMappingIDs []string // reserved cluster PCI mappings for Spec.GPUModel, in guest order (nil = no GPU)
	// GPU is data.server.gpu of the server's row (GPURow), nil = no GPU.
	GPU map[string]any
	// SecurityGroups are firewall group ids the VM references (ServerSecurityGroups
	// resolves them; the platform always passes at least the project default).
	SecurityGroups []string
	// AssignIP picks net0's fixed address once the vmid is known, on a vnet whose zone has no
	// DHCP (nil = the zone's DHCP serves it). The caller owns the allocation and releases it
	// when CreateServer fails.
	AssignIP func(ctx context.Context, vmid int) (ip string, prefix int, gateway string, err error) `json:"-"`
	// Seed writes the server's NoCloud seed before its first boot (nil = PVE's own drive). It can wait long for its turn:
	// uuid is the VM's, to know it by then (VMConfigOf).
	Seed func(ctx context.Context, node string, vmid int, uuid string) error `json:"-"`
	// BuildName names the clone until the server is whole ("" = a new one, NewBuildName). A create that runs as a job
	// records it before the clone, so the job's next run finds what a run cut off left (building.go).
	BuildName string `json:"-"`
	// Cloned runs twice for a create that gets its server, for its job to record. First once PVE has accepted the
	// clone, with the clone's vmid and no uuid: the number can still turn out to be another create's, and it runs again
	// for the next one. Then once the clone's task is done, with the SMBIOS uuid PVE gave the VM: only that says which
	// VM is this create's, should the job's run stop later. An error undoes the clone.
	Cloned func(ctx context.Context, vmid int, uuid string) error `json:"-"`
	// SourceOK is asked right before each clone (nil = not asked): the wait for a vmid and the retries can take minutes,
	// in which the template can go and its vmid become another VM's. An error ends the create and is its answer.
	SourceOK func(ctx context.Context) error `json:"-"`
	// EgressDeny creates the server with its outbound traffic filtered (egressPolicy deny, egress.go): RecordEgress
	// stores what was asked first, then the platform's DNS rules, then policy_out DROP, all before the first boot.
	// false = policy_out ACCEPT, written explicitly whatever the clone inherited.
	EgressDeny   bool
	RecordEgress func(ctx context.Context, vmid int, uuid string) error `json:"-"`
	// SpreadGroup rides the VM's tags: the scheduler keeps a group's members apart.
	SpreadGroup string
	// LoadBalancerID marks the VM as a load balancer's appliance ("" for a tenant's server).
	LoadBalancerID string
	// StillWanted is asked once more just before the build gets its name (nil = not asked): an error undoes the
	// create and is its answer. The platform passes its gate on new usage, so a project that started its deletion
	// during the minutes of a create does not end up with a server its teardown has already passed by.
	StillWanted func(ctx context.Context) error `json:"-"`
	// createdUnix is the identity stamp, set by CreateServer.
	createdUnix int64
}

// vmTags renders the identity tags for a create/read-back.
func (r CreateServerReq) vmTags() string {
	tags := []string{TagManaged, FlavorTag(r.Spec.Slug), ImageTag(r.ImageSlug), ProfileTag(r.Spec.StorageProfile), CreatedTag(r.createdUnix)}
	if r.Spec.GPUModel != "" && r.Spec.GPUCount > 0 {
		tags = append(tags, GPUTag(r.Spec.GPUModel, r.Spec.GPUCount))
	}
	if r.SpreadGroup != "" {
		tags = append(tags, SpreadTag(r.SpreadGroup))
	}
	if r.LoadBalancerID != "" {
		tags = append(tags, LBTag(r.LoadBalancerID))
	}
	return JoinTags(tags...)
}

// createTimeout bounds one create end-to-end (full clones copy the whole disk).
const createTimeout = 15 * time.Minute

// CreateServer clones the template, applies the flavor + cloud-init config,
// resizes the root disk and starts the VM. Returns the cache row (the sync
// refreshes it within a cycle).
func (s *Service) CreateServer(ctx context.Context, req CreateServerReq) (*cloud.CloudResource, error) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	pool := s.PoolFor(req.ProjectID)
	if err := s.refuseWorkerGroups(ctx, req.ProjectID, req.SecurityGroups); err != nil {
		return nil, err
	}
	// A group whose members a rule allows takes only a server with an assigned address (memberset.go). Refused here,
	// before the clone; the attach below looks again under the lock.
	if req.AssignIP == nil && len(req.SecurityGroups) > 0 {
		sets, err := s.projectMemberSets(ctx, req.ProjectID)
		if err != nil {
			return nil, err
		}
		for _, g := range req.SecurityGroups {
			if slices.Contains(sets, MemberSetName(g)) {
				groups, err := s.projectGroups(ctx, req.ProjectID)
				if err != nil {
					return nil, err
				}
				return nil, errMemberOnDHCP(req.Name, groups[g])
			}
		}
	}

	// The clone is made under a build name and gets req.Name in the last write before the start (building.go).
	buildName := cmp.Or(req.BuildName, NewBuildName())
	var accepted func(int) error
	if req.Cloned != nil {
		accepted = func(id int) error { return req.Cloned(ctx, id, "") }
	}
	vmid, upid, err := s.cloneRetry(ctx, req.TemplateNode, req.TemplateVMID, CloneOpts{
		Name: buildName, Pool: pool, Target: req.TargetNode, Storage: req.Storage, Full: true,
	}, req.SourceOK, accepted)
	if err != nil {
		err = fmt.Errorf("pve create: clone: %w", err)
		if upid == "" {
			return nil, err
		}
		// A task was accepted: whatever its wait says, a clone may exist or still be written.
		return nil, s.undoClone(ctx, vmid, upid, buildName, err)
	}
	node := req.TargetNode
	if node == "" {
		node = req.TemplateNode
	}

	uuid := "" // the VM's, once its config is read
	undo := func(cause error) error { return s.undoBuild(ctx, node, vmid, buildName, uuid, cause) }

	// Every NIC the platform leaves on the VM carries firewall=1 — the cloned
	// template's NICs included — or no group / ipfilter applies to it.
	cloned, err := s.C.GetVMConfig(ctx, node, vmid)
	if err != nil {
		return nil, undo(fmt.Errorf("pve create: read config: %w", err))
	}
	uuid = vmConfigUUID(cloned)
	if req.Cloned != nil {
		if uuid == "" { // PVE gives every clone one; without it the job could not know its server again and would build a second
			return nil, undo(errors.New("pve create: the clone has no SMBIOS uuid to record"))
		}
		if err := req.Cloned(ctx, vmid, uuid); err != nil {
			return nil, undo(fmt.Errorf("pve create: record the clone: %w", err))
		}
	}
	req.createdUnix = nowUTC().Unix()
	params := nicFirewallParams(cloned)
	drop := extraNICKeys(cloned)
	for _, k := range drop {
		delete(params, k)
	}
	ipconfig0, fixedIP := "ip=dhcp", ""
	if req.AssignIP != nil {
		ip, prefix, gw, aerr := req.AssignIP(ctx, vmid)
		if aerr != nil {
			return nil, undo(aerr)
		}
		fixedIP = ip
		ipconfig0 = fmt.Sprintf("ip=%s/%d,gw=%s", ip, prefix, gw)
	}
	// Flavor + cloud-init + identity tags. sshkeys is the PVE quirk: the value must
	// be URI-encoded ONCE MORE inside the form encoding.
	for k, v := range map[string]string{
		"cores":     strconv.Itoa(req.Spec.VCPUs),
		"memory":    strconv.Itoa(req.Spec.RAMMb),
		"agent":     "1", // guest agent gives the sync its IP addresses
		"tags":      req.vmTags(),
		"ipconfig0": ipconfig0,
	} {
		params[k] = v
	}
	if len(req.GPUMappingIDs) > 0 {
		for k, v := range GPUCreateParams(req.GPUMappingIDs) {
			params[k] = v
		}
	}
	if req.SSHKeys != "" {
		// PVE uri-unescapes the value: "+" stays literal, so spaces must be %20.
		params["sshkeys"] = strings.ReplaceAll(url.QueryEscape(strings.TrimSpace(req.SSHKeys)), "+", "%20")
	}
	if req.Password != "" {
		params["cipassword"] = req.Password
	}
	if req.Bridge != "" {
		params["net0"] = "virtio,bridge=" + req.Bridge + ",firewall=1"
	}
	// An image made from a server with GPUs has them in its config: a server gets the cards placed for it, or none.
	for _, k := range inheritedDevices(cloned) {
		if _, set := params[k]; !set {
			drop = append(drop, k)
		}
	}
	cfgUPID, err := s.C.SetVMConfig(ctx, node, vmid, params, drop...)
	if err == nil {
		err = s.C.WaitTask(ctx, cfgUPID)
	}
	if err != nil {
		// The clone exists but is misconfigured — destroy it rather than leak a
		// half-built VM into the pool (billing would meter it).
		return nil, undo(fmt.Errorf("pve create: configure: %w", err))
	}

	// Root disk grow (PVE cannot shrink; template smaller than flavor is the norm). A disk that is already as large
	// (a project image larger than the flavor's disk) is left. A grow that fails fails the create: the server would
	// come up with the template's few GiB and be reported, and billed, as the size that was asked for.
	rootGiB := req.RootDiskGiB
	if rootGiB == 0 {
		rootGiB = req.Spec.DiskGb
	}
	if rootGiB > 0 {
		if err := s.growRootDisk(ctx, node, vmid, rootGiB); err != nil {
			return nil, undo(fmt.Errorf("pve create: grow root disk to %d GiB: %w", rootGiB, err))
		}
	}

	// Firewall before the first boot: a VM never runs unfiltered. Failure destroys
	// it rather than start it open. A clone inherits the source's firewall config, so a
	// server made from a project image starts from its groups: only the chosen ones stay. A chosen group deleted
	// while the clone ran refuses the create (attachNewServer).
	err = s.clearVMRules(ctx, node, vmid)
	if err == nil {
		err = s.fwLocked(ctx, func(ctx context.Context) error { return s.attachNewServer(ctx, req, node, vmid, fixedIP) })
	}
	if err == nil {
		err = s.SecureVM(ctx, node, vmid)
	}
	if err == nil && fixedIP != "" {
		err = s.SetIPFilter(ctx, node, vmid, "net0", []string{fixedIP + "/32"})
	}
	if err == nil && !req.EgressDeny {
		err = s.writeOpenEgress(ctx, node, vmid)
	}
	if err == nil && req.EgressDeny {
		if req.RecordEgress != nil {
			err = req.RecordEgress(ctx, vmid, uuid)
		}
		if err == nil {
			_, err = s.DenyEgress(ctx, node, vmid)
		}
	}
	if err != nil {
		return nil, undo(fmt.Errorf("pve create: firewall: %w", err))
	}
	if req.Seed != nil {
		if err := req.Seed(ctx, node, vmid, uuid); err != nil {
			return nil, undo(fmt.Errorf("pve create: seed: %w", err))
		}
	}

	if req.StillWanted != nil {
		if err := req.StillWanted(ctx); err != nil {
			return nil, undo(err)
		}
	}

	// The build is whole: it gets its name. From here the VM is a server, whatever happens to this request; before,
	// it is RemoveStaleBuilds's.
	up, err := s.C.SetVMConfig(ctx, node, vmid, map[string]string{"name": req.Name})
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return nil, undo(fmt.Errorf("pve create: finish: %w", err))
	}

	// A server that does not start is still the server that was asked for: it stays, stopped, and the answer says so.
	var startErr error
	if up, serr := s.C.StartVM(ctx, node, vmid); serr != nil {
		startErr = serr
	} else {
		startErr = s.C.WaitTask(ctx, up)
	}

	cr, err := s.readBackServer(ctx, node, vmid, req)
	if err != nil {
		// A VM with no row that keeps running would hold addresses the caller is about to give back.
		return nil, undo(err)
	}
	if startErr != nil {
		slog.Warn("pve create: the server was created but did not start", "project", req.ProjectID, "vmid", vmid, "node", node, "err", startErr)
		cr.Data[DataCreateWarning] = createNotStarted
	}
	return cr, nil
}

// DataCreateWarning is the key, on the row a create answers with, of what the create could not do on a server it
// still made (it did not start). The next sync writes the row without it.
const DataCreateWarning = "createWarning"

const createNotStarted = "The server was created but could not be started. Start it from its page; if it does not start, contact support."

// ResumedServer is the server a create made whole before its run stopped (a restart after the rename): vmid holds
// req.Name, with the portal's tag, in the project's pool. It is started if it does not run and req.StillWanted lets
// it (a project suspended or being deleted since keeps it stopped), and read back as CreateServer answers. nil = vmid
// holds no such server, so nothing of that run is left there. uuid is the SMBIOS uuid of the VM the run cloned:
// another VM under vmid is not it, whatever its name. "" = not recorded (an earlier release ran the build): a VM with
// the name and the tag can then be this create's or another one's of that name, and the answer is ErrBuildUnproven.
// ErrBuildBusy: vmid is on a node that is down, so whether it holds the server cannot be told yet.
func (s *Service) ResumedServer(ctx context.Context, req CreateServerReq, vmid int, uuid string) (*cloud.CloudResource, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Type != "qemu" || r.VMID != vmid {
			continue
		}
		if r.Pool != s.PoolFor(req.ProjectID) || r.Template == 1 {
			return nil, nil
		}
		if r.NodeDown {
			return nil, ErrBuildBusy
		}
		cfg, err := s.C.GetVMConfig(ctx, r.Node, vmid)
		if err != nil {
			return nil, err
		}
		if cfg.Str("name") != req.Name || !hasTag(cfg.Str("tags"), TagManaged) || (uuid != "" && vmConfigUUID(cfg) != uuid) {
			return nil, nil
		}
		if uuid == "" {
			return nil, ErrBuildUnproven
		}
		req.createdUnix, _ = strconv.ParseInt(CreatedStamp(cfg.Str("tags")), 10, 64)
		st, err := s.C.GetVMStatus(ctx, r.Node, vmid)
		if err != nil {
			return nil, err
		}
		var startErr error
		if st.Status != "running" && (req.StillWanted == nil || req.StillWanted(ctx) == nil) {
			if up, err := s.C.StartVM(ctx, r.Node, vmid); err != nil {
				startErr = err
			} else {
				startErr = s.C.WaitTask(ctx, up)
			}
		}
		cr, err := s.readBackServer(ctx, r.Node, vmid, req)
		if err == nil && startErr != nil {
			slog.Warn("pve create: the resumed server did not start", "project", req.ProjectID, "vmid", vmid, "err", startErr)
			cr.Data[DataCreateWarning] = createNotStarted
		}
		return cr, err
	}
	return nil, nil
}

// growRootDisk grows the boot disk to gib, and does nothing for a disk that is already that large or a VM without
// a boot disk (bootSlot). The sizes are compared in bytes, as ResizeServer does: ParseDisks rounds up, so a 3584M disk
// would count as the 4 GiB it is not. A size too large to count in bytes fails, as Proxmox refused it before.
func (s *Service) growRootDisk(ctx context.Context, node string, vmid, gib int) error {
	target, err := volumeTargetBytes(gib)
	if err != nil {
		return err
	}
	cfg, err := s.C.GetVMConfig(ctx, node, vmid)
	if err != nil {
		return err
	}
	slot := bootSlot(cfg)
	if slot == "" {
		return nil
	}
	if cur, ok := diskSizeBytes(cfg.Str(slot)); ok && cur >= target {
		return nil
	}
	up, err := s.C.ResizeDisk(ctx, node, vmid, slot, fmt.Sprintf("%dG", gib))
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// VMLeftError: a create failed and the VM it made is not known to be gone. Its addresses stay held, since the VM may
// still be using them. The VM still has its build name, so no sync takes it for a server: RemoveStaleBuilds destroys
// it once it is past buildingGrace, and the sync frees its addresses then.
type VMLeftError struct {
	VMID int
	Err  error
}

func (e *VMLeftError) Error() string {
	return fmt.Sprintf("pve create: vm %d not confirmed destroyed: %v", e.VMID, e.Err)
}
func (e *VMLeftError) Unwrap() error { return e.Err }

// leftUnlessGone answers cause when the cluster does not list vmid and its id is free, and a VMLeftError when it is not so
// or cannot be asked. Asking the VM itself cannot tell: a token whose rights come from the pool gets 403 for a VM that
// left it.
func (s *Service) leftUnlessGone(ctx context.Context, vmid int, cause error) error {
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil || slices.ContainsFunc(rows, func(r ClusterResource) bool { return r.Type == "qemu" && r.VMID == vmid }) {
		return &VMLeftError{VMID: vmid, Err: cause}
	}
	if free, err := s.C.VMIDFree(ctx, vmid); err != nil || !free { // the list can lag a clone by seconds
		return &VMLeftError{VMID: vmid, Err: cause}
	}
	return cause
}

// undoBuild destroys the VM of a create that failed or stopped and answers cause, or a VMLeftError unless PVE confirms
// the VM is gone: its destroy task ended well, or the cluster does not list it and its id is free. It has its own clock:
// the create's may be what ran out.
//
// The vmid alone does not say that the VM is still the create's, so that is asked before the stop and again before the
// destroy: the stop's task can take minutes, in which the number can go to another create. A job that lost its lease
// leaves the VM to its next run (VMLeftError), which removes it (RemoveBuild) and gives back what it held, or has taken
// it as its server by now. That holds also when the lease went after the create had ended for another reason, such as a
// stop of its process (durablejobs.LeaseLost). Any other caller destroys only the VM of uuid, or of buildName while
// uuid is not known ("").
func (s *Service) undoBuild(ctx context.Context, node string, vmid int, buildName, uuid string, cause error) error {
	create := ctx
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	// ours: the VM is this create's to touch. Otherwise answer is what the undo ends with.
	ours := func() (ok bool, answer error) {
		if errors.Is(cause, durablejobs.ErrLeaseLost) || durablejobs.LeaseLost(create) {
			return false, &VMLeftError{VMID: vmid, Err: cause}
		}
		cfg, err := s.C.GetVMConfig(ctx, node, vmid)
		switch {
		case err != nil: // gone, or on another node, or not to be read: whose it is cannot be told, so it is not touched
			return false, s.leftUnlessGone(ctx, vmid, cause)
		case uuid != "" && vmConfigUUID(cfg) == uuid, uuid == "" && cfg.Str("name") == buildName:
			return true, nil
		case vmConfigUUID(cfg) == "": // nothing to tell it by, and it can be this create's, named meanwhile
			return false, &VMLeftError{VMID: vmid, Err: cause}
		}
		return false, cause // another create's VM holds the number: nothing of this create is left
	}
	if ok, answer := ours(); !ok {
		return answer
	}
	if up, err := s.C.StopVM(ctx, node, vmid); err == nil {
		_ = s.C.WaitTask(ctx, up)
	}
	if ok, answer := ours(); !ok {
		return answer
	}
	up, err := s.C.DeleteVM(ctx, node, vmid)
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err == nil {
		return cause
	}
	return s.leftUnlessGone(ctx, vmid, cause)
}

// destroyBestEffort reaps a half-created VM (stop → delete, errors swallowed).
func (s *Service) destroyBestEffort(ctx context.Context, node string, vmid int) {
	if up, err := s.C.StopVM(ctx, node, vmid); err == nil {
		_ = s.C.WaitTask(ctx, up)
	}
	if up, err := s.C.DeleteVM(ctx, node, vmid); err == nil {
		_ = s.C.WaitTask(ctx, up)
	}
}

// readBackServer builds the cache row from node-scoped live state.
func (s *Service) readBackServer(ctx context.Context, node string, vmid int, req CreateServerReq) (*cloud.CloudResource, error) {
	st, err := s.C.GetVMStatus(ctx, node, vmid)
	if err != nil {
		return nil, fmt.Errorf("pve create: read back vm %d: %w", vmid, err)
	}
	r := ClusterResource{
		VMID: vmid, Name: st.Name, Node: node, Status: st.Status, Lock: st.Lock,
		Tags:   req.vmTags(),
		MaxCPU: float64(req.Spec.VCPUs), MaxMem: int64(req.Spec.RAMMb) << 20,
		MaxDisk: int64(req.Spec.DiskGb) << 30,
	}
	if st.MaxDisk > 0 { // a project image can be larger than the flavor's disk
		r.MaxDisk = st.MaxDisk
	}
	if r.Name == "" {
		r.Name = req.Name
	}
	now := nowUTC()
	data := ServerData(r, s.ServerAddresses(ctx, r), nil)
	if req.GPU != nil {
		data["server"].(map[string]any)["gpu"] = req.GPU
	}
	return &cloud.CloudResource{
		ExternalID: strconv.Itoa(vmid),
		ProjectID:  req.ProjectID,
		Region:     req.Region,
		Type:       cloud.TypeServer,
		Data:       data,
		CreatedAt:  &now, UpdatedAt: &now,
		Info: &cloud.Info{CreatedAt: &now, UpdatedAt: &now},
	}, nil
}

// opTimeout bounds one power/config operation.
const opTimeout = 5 * time.Minute

// PoweredOn reports a VM holding a QEMU process, which has to be stopped before it is off or can be destroyed. A suspended VM
// reads "paused", not "running": a project's VMs are paused while it is DISABLED, and its members can still stop and delete them.
func (r *ClusterResource) PoweredOn() bool { return r.Status == "running" || r.Status == "paused" }

// ErrNotInProject is ResolveVM refusing a vmid that names no VM of the project's pool. Tenant input reaches it (an attach
// target, a load balancer member), so callers answer it as a missing server, not as a failing backend.
var ErrNotInProject = errors.New("pve: server not in this project")

// attachNewServer gives a server being created its groups, under the firewall lock. The groups were resolved before
// the clone, which takes its time: one deleted since is refused here, because a server that names a missing group
// stops every firewall update on its node. The server joins the members of each group a rule names.
func (s *Service) attachNewServer(ctx context.Context, req CreateServerReq, node string, vmid int, fixedIP string) error {
	if len(req.SecurityGroups) == 0 {
		return nil // a load balancer's appliance: its rules are its listeners'
	}
	groups, err := s.projectGroups(ctx, req.ProjectID)
	if err != nil {
		return err
	}
	for _, g := range req.SecurityGroups {
		name, owned := groups[g]
		if !owned {
			return conflictf("Security group %s was deleted while the server was being created", g)
		}
		set, named, err := s.memberSetOf(ctx, req.ProjectID, g)
		if err != nil {
			return err
		}
		if named && fixedIP == "" {
			return errMemberOnDHCP(req.Name, name)
		}
		if err := s.C.AddVMGroupRule(ctx, node, vmid, g); err != nil {
			return err
		}
		if named {
			if err := s.addMember(ctx, set, fixedIP); err != nil {
				return err
			}
		}
	}
	return nil
}

// ResolveVM finds a pool VM by vmid string, verifying pool membership — the
// per-op ownership re-check (platform-is-the-PDP): a cached row names the vmid,
// but the pool is re-verified against the live cluster before any mutation.
func (s *Service) ResolveVM(ctx context.Context, projectID, externalID string) (*ClusterResource, error) {
	vmid, err := strconv.Atoi(externalID)
	if err != nil {
		return nil, fmt.Errorf("%w: bad vmid %q", ErrNotInProject, externalID)
	}
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return nil, err
	}
	pool := s.PoolFor(projectID)
	for i := range rows {
		if rows[i].Type == "qemu" && rows[i].VMID == vmid {
			if rows[i].Pool != pool {
				return nil, fmt.Errorf("%w: vm %d is not in project pool %s", ErrNotInProject, vmid, pool)
			}
			// cluster/resources lags a just-finished task by seconds: pool and node come
			// from it, power state, name and config from the node itself (when it answers).
			r := &rows[i]
			if !r.NodeDown {
				if st, err := s.C.GetVMStatus(ctx, r.Node, vmid); err != nil {
					r.StatusErr = err
				} else {
					r.Status, r.Lock = st.Status, st.Lock
					r.Tags, r.MaxCPU, r.MaxMem, r.MaxDisk = st.Tags, st.CPUs, st.MaxMem, st.MaxDisk
					if st.Name != "" { // an answer without a name must not hide a build the list names
						r.Name = st.Name
					}
					if st.QMPStatus == "paused" { // a suspended billing profile or disabled project
						r.Status = "paused"
					}
				}
			}
			// A VM whose create has not finished is nobody's server yet (building.go). The list keeps the build name
			// for seconds after the create's rename: its name counts only when the node could not be asked.
			if IsBuildName(r.Name) {
				return nil, fmt.Errorf("%w (vm %d)", ErrBuilding, vmid)
			}
			return r, nil
		}
	}
	return nil, nil // vanished — caller archives the row
}

// ServerAddresses is the VM's addresses in the API shape: what the guest agent reports, or
// failing that (stopped, still booting, no agent) the static ipconfigN of its config. An
// address on ipconfig1+ is a public-NIC address, the rest are private. A load balancer's
// appliance is never asked: a pair's public addresses are the balancer's (vmInventory.addresses).
func (s *Service) ServerAddresses(ctx context.Context, r ClusterResource) map[string]any {
	cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
	if err != nil {
		return map[string]any{}
	}
	public := map[string]bool{}
	var configured []any
	for _, key := range nicKeys(cfg) {
		addr := ipconfigAddr(cfg.Str("ipconfig" + key[3:]))
		if addr == "" {
			continue
		}
		configured = append(configured, addr)
		public[addr] = key != "net0"
	}
	var addrs []any
	if r.Status == "running" && LBOfTags(r.Tags) == "" {
		if ifaces, err := s.C.AgentNetworkInterfaces(ctx, r.Node, r.VMID); err == nil {
			if private, ok := AgentAddresses(ifaces)["private"].([]any); ok {
				addrs = private
			}
		}
	}
	if len(addrs) == 0 {
		slices.SortFunc(configured, func(a, b any) int { return cmp.Compare(a.(string), b.(string)) })
		for _, a := range configured {
			addrs = append(addrs, map[string]any{"addr": a, "version": 4})
		}
	}
	out := map[string]any{}
	seen := map[string]bool{}
	for _, a := range addrs {
		addr := a.(map[string]any)["addr"].(string)
		seen[addr] = true
		group := "private"
		if public[addr] {
			group = "public"
		}
		list, _ := out[group].([]any)
		out[group] = append(list, a)
	}
	// A public address the guest has not brought up yet (it needs a reboot) is still its address.
	for _, a := range configured {
		if addr := a.(string); public[addr] && !seen[addr] {
			list, _ := out["public"].([]any)
			out["public"] = append(list, map[string]any{"addr": addr, "version": 4})
		}
	}
	return out
}

// ipconfigAddr extracts the static address of an ipconfigN value ("" for dhcp or none).
func ipconfigAddr(val string) string {
	for _, p := range strings.Split(val, ",") {
		if v, ok := strings.CutPrefix(p, "ip="); ok && v != "dhcp" && v != "manual" {
			addr, _, _ := strings.Cut(v, "/")
			return addr
		}
	}
	return ""
}

// DeleteServer stops (hard) and destroys a VM.
func (s *Service) DeleteServer(ctx context.Context, projectID, externalID string) error {
	if s.HolderOperations != nil {
		ctx, release, err := s.beginHolders(ctx, projectID)
		if err != nil {
			return err
		}
		defer release()
		vm, err := s.ResolveVM(ctx, projectID, externalID)
		if err != nil || vm == nil {
			return err
		}
		return s.deleteFencedServer(ctx, projectID, vm, false)
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return nil // already gone
	}
	// HA would restart what we stop below.
	if err := s.disableProtectionOn(ctx, vm); err != nil {
		return err
	}
	s.waitReplicaRemoved(ctx, vm.VMID)
	if vm.PoweredOn() {
		if up, err := s.C.StopVM(ctx, vm.Node, vm.VMID); err == nil {
			_ = s.C.WaitTask(ctx, up)
		}
	}
	up, err := s.C.DeleteVM(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// PowerAction runs one FE power verb. It answers once Proxmox has accepted the task and returns its UPID; a refusal
// Proxmox answers at once (a 403, a VM that is not running, a host that is down, a lock "got timeout") is still an
// error here. An UPID of "" is a no-op (the VM is already in the state asked for). FollowPowerTask waits for the
// task; the API answers at acceptance and shows a later failure on the server's row.
func (s *Service) PowerAction(ctx context.Context, projectID, externalID, verb string) (UPID, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return "", err
	}
	if vm == nil {
		return "", fmt.Errorf("pve: vm %s not found", externalID)
	}
	if vm.NodeDown { // what follows reads a stop of a VM that is not running as already done
		return "", conflictf("The host of this server is down. Try again when it is back")
	}
	running := vm.Status == "running"
	var up UPID
	switch verb {
	case "START":
		if running {
			return "", nil
		}
		if vm.Status == "paused" { // a resume that did not reach it: a project that can start things is not held
			up, err = s.C.ResumeVM(ctx, vm.Node, vm.VMID)
			break
		}
		up, err = s.C.StartVM(ctx, vm.Node, vm.VMID)
	case "STOP", "SHUTOFF", "SHUTDOWN":
		if !vm.PoweredOn() {
			return "", nil
		}
		up, err = s.C.ShutdownVM(ctx, vm.Node, vm.VMID, 60) // forceStop: PVE stops a paused VM at once
	case "REBOOT_SOFT", "SOFTREBOOT", "REBOOT":
		if !running {
			return "", conflictf("Server %s is not running", vm.Name)
		}
		up, err = s.C.RebootVM(ctx, vm.Node, vm.VMID)
	case "REBOOT_HARD", "HARDREBOOT":
		if !running {
			return "", conflictf("Server %s is not running", vm.Name)
		}
		up, err = s.C.ResetVM(ctx, vm.Node, vm.VMID)
	default:
		return "", fmt.Errorf("pve: unsupported power verb %q", verb)
	}
	if err != nil {
		return "", err
	}
	return up, nil
}

// FollowPowerTask waits for a power task PowerAction accepted and returns the tenant-facing fault text of a task
// Proxmox ended failed ("" when it succeeded). err reports that the outcome is not yet known (ctx ended, or a poll
// that failed for good): the caller asks again later. For an HA-managed VM the task only asks the HA stack and ends
// at once (lab: 2 s, the VM changed state up to 20 s later), so it then waits for the VM to reach the state as
// waitHAPower does (best effort: after a minute the row follows at the next sample).
func (s *Service) FollowPowerTask(ctx context.Context, projectID, externalID string, up UPID, verb string) (fault string, err error) {
	if up == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout) // the task, then the HA wait when the VM is HA-managed
	defer cancel()
	werr := s.C.WaitTask(ctx, up)
	if werr != nil {
		var tf *TaskFailedError
		if errors.As(werr, &tf) {
			vm, rerr := s.ResolveVM(ctx, projectID, externalID)
			name := externalID
			if rerr == nil && vm != nil && vm.Name != "" {
				name = vm.Name
			}
			// The provider's own words are for the log only: they can carry an internal path or a UPID, so the
			// row gets the sanitized fault below.
			slog.Warn("pve power: task failed", "project", projectID, "server", externalID, "upid", tf.UPID, "exitStatus", tf.ExitStatus)
			return powerTaskFault(name, tf.ExitStatus), nil
		}
		return "", werr
	}
	if vm, rerr := s.ResolveVM(ctx, projectID, externalID); rerr == nil && vm != nil && HasTag(vm.Tags, tagProtected) {
		s.waitHAPower(ctx, vm, verb)
	}
	return "", nil
}

// powerTaskFault is the tenant-facing text of a power task Proxmox ended failed. The provider's own words go to the
// log (FollowPowerTask), not the row: they can carry an internal path or a UPID.
func powerTaskFault(name, exitStatus string) string {
	switch {
	case strings.Contains(exitStatus, "can't lock file") || strings.Contains(exitStatus, "VM is locked"):
		return fmt.Sprintf("Server %s was busy with another operation. Try again in a moment", name)
	case strings.Contains(exitStatus, "got timeout"):
		// The same words the request answered 409 with before power actions stopped waiting.
		return fmt.Sprintf("Server %s did not respond in time. If it is still booting, try again when it is up", name)
	}
	return fmt.Sprintf("The power action on server %s did not complete. Try again, or open its console to check it", name)
}

// ClearServerFault drops a power task's fault (data.server.fault) from a server row's data: a power action that
// Proxmox takes replaces what the last one left. The sync and the refreshes keep the fault until then (CarryServerFault).
func ClearServerFault(data map[string]any) {
	if srv, ok := data["server"].(map[string]any); ok {
		delete(srv, "fault")
	}
}

// CarryServerFault copies a server's power fault (data.server.fault) from the stored row into a fresh read of the VM.
// Only the power task runner writes it; a full sync, a sample or a refresh after an action does not know it.
func CarryServerFault(stored, fresh map[string]any) {
	old, _ := stored["server"].(map[string]any)
	cur, _ := fresh["server"].(map[string]any)
	if old == nil || cur == nil {
		return
	}
	if f, ok := old["fault"]; ok {
		if _, has := cur["fault"]; !has {
			cur["fault"] = f
		}
	}
}

// ResizeServer applies a new flavor: graceful stop when running, set cores/memory + flavor tag, grow the root disk when the
// new flavor's is larger, start again if it was running. A flavor with another GPU model or count is refused before
// anything changes: a resize moves no cards. aliasOf names a mapping's GPU model (nil: only the server's tag is known).
func (s *Service) ResizeServer(ctx context.Context, projectID, externalID string, spec ServerSpec, headroomPct float64, aliasOf GPUAliasFunc) error {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	if s.HolderOperations != nil {
		var release func()
		var err error
		ctx, release, err = s.beginHolders(ctx, projectID)
		if err != nil {
			return err
		}
		defer release()
	}
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("pve: vm %s not found", externalID)
	}
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	// Proxmox applies pending changes at the stop below: a card taken off or added by hand would go or come with the resize.
	live, err := s.C.GetVMConfigCurrent(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(hostPCI(live), hostPCI(cfg)) {
		return conflictf("The GPUs of this server have a pending change in Proxmox, which a resize would apply. Ask the operator to apply or revert it, then resize")
	}
	gpus := GPUSpecsFromConfig(cfg, aliasOf)
	if gpus == nil {
		gpus = GPUSpecsFromTags(cfg.Str("tags"))
	}
	if model, count := cloud.GPUFromFlavor(gpus); count != spec.GPUCount || model != cloud.NormalizeGPUAlias(spec.GPUModel) {
		return conflictf("A resize cannot change the GPUs of a server. Choose a flavor with the same GPU model and count, or create a new server")
	}
	// Grow first: an unverified/full storage must not stop the VM or change its
	// flavor. ExtendVolume joins this holder session and preserves R1 intent and
	// effect checks; failures (including uncertain backend effects) propagate.
	if spec.DiskGb > 0 {
		target, err := volumeTargetBytes(spec.DiskGb)
		if err != nil {
			return err
		}
		cfg, err := s.volumeGrowthConfig(ctx, vm)
		if err != nil {
			return err
		}
		var root VMDisk
		for _, d := range ParseDisks(cfg) {
			if d.Boot {
				root = d
			}
		}
		if root.Slot == "" {
			return noBootDisk(vm)
		}
		current, known := diskSizeBytes(cfg.Str(root.Slot))
		if !known {
			return conflictf("The live boot disk size is unknown or invalid")
		}
		// A smaller flavor keeps the existing disk; never ask PVE to shrink.
		if target > current {
			if err := s.ExtendVolume(ctx, projectID, vm.VMID, root.VolID, spec.DiskGb, headroomPct); err != nil {
				return err
			}
		}
	}
	wasRunning := vm.Status == "running"
	if vm.PoweredOn() {
		if up, err := s.C.ShutdownVM(ctx, vm.Node, vm.VMID, 120); err == nil {
			if werr := s.C.WaitTask(ctx, up); werr != nil {
				return fmt.Errorf("pve resize: shutdown: %w", werr)
			}
			if werr := s.waitStopped(ctx, vm); werr != nil {
				return werr
			}
		} else {
			return fmt.Errorf("pve resize: shutdown: %w", err)
		}
	}
	// Swap the flavor tag in place; other tags survive.
	cfg, err = s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	var tags []string
	for _, t := range strings.Split(cfg.Str("tags"), ";") {
		if t != "" && !strings.HasPrefix(t, tagFlavorPref) {
			tags = append(tags, t)
		}
	}
	tags = append(tags, FlavorTag(spec.Slug))
	up, err := s.C.SetVMConfig(ctx, vm.Node, vm.VMID, map[string]string{
		"cores":  strconv.Itoa(spec.VCPUs),
		"memory": strconv.Itoa(spec.RAMMb),
		"tags":   JoinTags(tags...),
	})
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return fmt.Errorf("pve resize: configure: %w", err)
	}
	if wasRunning {
		up, err := s.C.StartVM(ctx, vm.Node, vm.VMID)
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		if err != nil {
			return fmt.Errorf("pve resize: start: %w", err)
		}
		if !s.waitUnderHA(ctx, vm, "START") {
			return conflictf("Server %s was resized but has not come back yet. Start it if it stays off", vm.Name)
		}
	}
	return nil
}

// RenameServer sets the VM name (display-only; vmid is the identity).
func (s *Service) RenameServer(ctx context.Context, projectID, externalID, name string) error {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("pve: vm %s not found", externalID)
	}
	up, err := s.C.SetVMConfig(ctx, vm.Node, vm.VMID, map[string]string{"name": name})
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// Console mints a one-shot VNC (or serial when serial=true) websocket target.
// The returned URL is the PVE backend socket; the platform console proxy dials it
// with the API-token header. password is the VNC ticket — noVNC must present it
// as the RFB credential. A serial session (termproxy) opens by sending "<user>:<ticket>\n".
func (s *Service) Console(ctx context.Context, projectID, externalID string, serial bool) (backendURL, user, password string, err error) {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return "", "", "", err
	}
	if vm == nil {
		return "", "", "", fmt.Errorf("pve: vm %s not found", externalID)
	}
	var t *VNCProxyTicket
	if serial {
		t, err = s.C.TermProxy(ctx, vm.Node, vm.VMID)
	} else {
		t, err = s.C.VNCProxy(ctx, vm.Node, vm.VMID)
	}
	if err != nil {
		return "", "", "", err
	}
	q := url.Values{}
	q.Set("port", t.PortString())
	q.Set("vncticket", t.Ticket)
	u := s.C.BaseURL() + qemuPath(vm.Node, vm.VMID) + "/vncwebsocket?" + q.Encode()
	return u, t.User, t.Ticket, nil
}

// imageBuildPrefix names a clone that is not a server: one CreateImage has not converted yet, or the
// disk donor of a rebuild (newRebuildDonorName). No sync takes it for a server.
const imageBuildPrefix = "pc-img-build-"

// CreateImage snapshots a pool VM into a project-owned template (full clone →
// convert). Returns the template's vmid; the IMAGE sync row follows.
func (s *Service) CreateImage(ctx context.Context, projectID, serverExtID, name string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	vm, err := s.ResolveVM(ctx, projectID, serverExtID)
	if err != nil {
		return 0, err
	}
	if vm == nil {
		return 0, fmt.Errorf("pve: server %s not found", serverExtID)
	}
	if err := refuseAppliance(vm); err != nil {
		return 0, err
	}
	newID, upid, err := s.takeVMID(ctx, func(id int) (UPID, error) {
		return s.C.CloneVM(ctx, vm.Node, vm.VMID, CloneOpts{
			NewID: id, Name: imageBuildPrefix + name, Pool: s.PoolFor(projectID), Full: true,
		})
	})
	if err != nil {
		return 0, err
	}
	if err := s.C.WaitTask(ctx, upid); err != nil {
		return 0, err
	}
	// The clone inherited the source VM's identity stamp. Dropping it keeps it from spreading to
	// every VM later cloned out of this template.
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, newID)
	if err == nil {
		var tags []string
		for _, t := range strings.Split(cfg.Str("tags"), ";") {
			if t != "" && !strings.HasPrefix(t, tagCreatedPref) {
				tags = append(tags, t)
			}
		}
		var up UPID
		if up, err = s.C.SetVMConfig(ctx, vm.Node, newID, map[string]string{"tags": JoinTags(tags...)}); err == nil {
			err = s.C.WaitTask(ctx, up)
		}
	}
	// A project image is seeded per server like any other: it must not keep this server's CD.
	if err == nil {
		err = s.dropSeedFromClone(ctx, vm.Node, newID)
	}
	if err != nil {
		s.destroyBestEffort(ctx, vm.Node, newID)
		return 0, err
	}
	tupid, err := s.C.ToTemplate(ctx, vm.Node, newID)
	if err != nil {
		s.destroyBestEffort(ctx, vm.Node, newID)
		return 0, err
	}
	if err := s.C.WaitTask(ctx, tupid); err != nil {
		s.destroyBestEffort(ctx, vm.Node, newID)
		return 0, err
	}
	up, err := s.C.SetVMConfig(ctx, vm.Node, newID, map[string]string{"name": name})
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		s.destroyBestEffort(ctx, vm.Node, newID)
		return 0, err
	}
	return newID, nil
}

// dropSeedFromClone clears what a clone inherited of its source's seed: the smbios serial (the seed
// URL with the source's token) and the seed CD, which a PVE cloud-init drive replaces.
func (s *Service) dropSeedFromClone(ctx context.Context, node string, vmid int) error {
	cfg, err := s.C.GetVMConfig(ctx, node, vmid)
	if err != nil {
		return err
	}
	slot, vol := cloudInitSlot(cfg), seedVolOf(cfg)
	params := map[string]string{}
	if v := cfg.Str("smbios1"); strings.Contains(v, "serial=") {
		params["smbios1"] = smbiosWithoutSerial(v)
	}
	var del []string
	if vol != "" {
		del = append(del, slot)
	}
	if len(params) > 0 || len(del) > 0 {
		up, err := s.C.SetVMConfig(ctx, node, vmid, params, del...)
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		if err != nil {
			return err
		}
	}
	if slot != "" && vol == "" {
		return nil // still has PVE's drive
	}
	storage, _, ok := strings.Cut(cfg.Str(bootSlot(cfg)), ":")
	if !ok {
		return nil
	}
	if slot == "" {
		if slot = freeSeedSlot(cfg); slot == "" {
			return errNoSeedSlot
		}
	}
	up, err := s.C.SetVMConfig(ctx, node, vmid, map[string]string{slot: storage + ":cloudinit"})
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	return err
}

// SetPassword changes a user's password in a running guest through its agent. The guest's own
// users are the guest's business: an unknown user comes back as the agent's error.
func (s *Service) SetPassword(ctx context.Context, projectID, externalID, username, password string) error {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("pve: vm %s not found", externalID)
	}
	if vm.Status != "running" {
		return conflictf("Start server %s to set a password: the guest agent does it", vm.Name)
	}
	err = s.C.AgentSetUserPassword(ctx, vm.Node, vm.VMID, username, password)
	if IsForbidden(err) {
		return conflictf("The provider's API token cannot set guest passwords (it needs VM.GuestAgent.Unrestricted)")
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Status >= 500 {
		// A 500 is the agent answering (or not): no agent yet, or no such user.
		return conflictf("The guest agent could not set the password for user %q: %s", username, ae.Message)
	}
	return err
}

// DefaultUserOf is the login user of a server's image: cloud images name it after the distro.
func DefaultUserOf(imageSlug string) string {
	first, _, _ := strings.Cut(imageSlug, "-")
	switch first {
	case "debian", "ubuntu", "fedora", "centos", "rocky", "almalinux", "alpine", "arch", "cachyos", "omarchy":
		return first
	case "rhel":
		return "cloud-user"
	}
	return "root"
}

// RebuildReq drives RebuildServer.
type RebuildReq struct {
	ProjectID, ServerID string
	TemplateVMID        int
	TemplateNode        string
	ImageSlug           string
	SourceOK            func(ctx context.Context) error // as CreateServerReq's
	// Reseed runs once the new disk is in, before the first boot (nil = PVE's own drive).
	Reseed func(ctx context.Context, node string, vmid int) error
}

// RebuildServer replaces a server's boot disk with a fresh copy of an image; its identity (vmid, NICs,
// addresses, firewall, data disks) stays. The sequence never leaves the VM without a disk: the old one
// is parked as unusedN while the new one moves in and only removed once it did, and any failure until
// then puts it back. PVE moves a disk between VMs only on one node and storage, so the copy lands on
// the storage the old disk is on. A boot disk with snapshots cannot be moved away from: 409.
// It answers the volid of the old boot disk once that disk is destroyed, also next to an error of a later step, and ""
// while the old disk still exists: the caller's proof that the volume's row can go.
//
// It holds the project's lease, as a resize does: a delete of the server waits for it. Without it a delete could run
// during the donor clone (minutes), PVE could give the freed vmid to a new VM, and the steps after the clone would
// stop that VM and destroy its boot disk. The VM's identity is read again after the clone all the same.
func (s *Service) RebuildServer(ctx context.Context, req RebuildReq) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	if s.HolderOperations != nil {
		var release func()
		var err error
		ctx, release, err = s.beginHolders(ctx, req.ProjectID)
		if err != nil {
			return "", err
		}
		defer release()
	}
	vm, err := s.ResolveVM(ctx, req.ProjectID, req.ServerID)
	if err != nil {
		return "", err
	}
	if vm == nil {
		return "", fmt.Errorf("pve: vm %s not found", req.ServerID)
	}
	node := vm.Node
	snaps, err := s.C.ListSnapshots(ctx, node, vm.VMID)
	if err != nil {
		return "", err
	}
	for _, sn := range snaps {
		if sn.Name != "current" {
			return "", conflictf("Delete the snapshots of server %s before rebuilding it", vm.Name)
		}
	}
	cfg, err := s.C.GetVMConfig(ctx, node, vm.VMID)
	if err != nil {
		return "", err
	}
	slot := bootSlot(cfg)
	if slot == "" {
		return "", noBootDisk(vm)
	}
	oldVal := cfg.Str(slot)
	oldVol, _, _ := strings.Cut(oldVal, ",")
	storage, _, _ := strings.Cut(oldVol, ":")
	oldGiB := 0
	for _, d := range ParseDisks(cfg) {
		if d.Slot == slot {
			oldGiB = d.SizeGiB
		}
	}

	// The fresh disk first: nothing has happened to the server if this fails.
	donorName := newRebuildDonorName(time.Now(), req.ServerID)
	tmpID, clone, err := s.cloneRetry(ctx, req.TemplateNode, req.TemplateVMID, CloneOpts{
		Name: donorName, Pool: s.PoolFor(req.ProjectID), Target: nodeIfOther(node, req.TemplateNode), Storage: storage, Full: true,
	}, req.SourceOK, nil)
	if err != nil {
		if clone != "" {
			err = s.undoClone(ctx, tmpID, clone, donorName, err)
		}
		return "", fmt.Errorf("pve rebuild: clone: %w", err)
	}
	defer s.destroyBestEffort(context.WithoutCancel(ctx), node, tmpID)
	donor, err := s.C.GetVMConfig(ctx, node, tmpID)
	if err != nil {
		return "", fmt.Errorf("pve rebuild: read the new disk's VM: %w", err)
	}
	tmpSlot := bootSlot(donor)
	if tmpSlot == "" {
		return "", conflictf("Image %s has no boot disk", req.ImageSlug)
	}
	// Still the VM read at the start, and it still boots from that disk: PVE hands a freed vmid out again, the project's
	// lease does not hold off an edit in Proxmox, and the steps below stop the VM and replace the disk. It answers the
	// digest of the config it read, so that the detach is refused when one more edit comes in between.
	unchanged := func() (string, error) {
		now, err := s.C.GetVMConfig(ctx, node, vm.VMID)
		if err != nil {
			return "", fmt.Errorf("pve rebuild: read the server again: %w", err)
		}
		if vmConfigUUID(now) != vmConfigUUID(cfg) || TagValue(now.Str("tags"), tagCreatedPref) != TagValue(cfg.Str("tags"), tagCreatedPref) ||
			bootSlot(now) != slot || now.Str(slot) != oldVal {
			return "", conflictf("Server %s changed while its new disk was copied, so nothing was changed on it", vm.Name)
		}
		return now.Str("digest"), nil
	}
	restart := func() {
		if vm.Status == "running" {
			rctx := context.WithoutCancel(ctx)
			if up, err := s.C.StartVM(rctx, node, vm.VMID); err == nil {
				_ = s.C.WaitTask(rctx, up)
			}
		}
	}
	digest, err := unchanged()
	if err != nil {
		return "", err
	}

	if vm.PoweredOn() {
		up, err := s.C.StopVM(ctx, node, vm.VMID)
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		if err != nil {
			return "", fmt.Errorf("pve rebuild: stop: %w", err)
		}
		if err := s.waitStopped(ctx, vm); err != nil {
			return "", err
		}
		// A stop takes time, and it applies the changes that waited for one, which is a new digest.
		if digest, err = unchanged(); err != nil {
			restart()
			return "", err
		}
	}
	// Removing a disk from its slot parks it as unusedN.
	up, err := s.C.SetVMConfig(ctx, node, vm.VMID, map[string]string{"digest": digest}, slot)
	if err != nil { // refused, as after an edit since the last look: nothing was detached
		restart()
		return "", fmt.Errorf("pve rebuild: detach: %w", err)
	}
	if err := s.C.WaitTask(ctx, up); err != nil {
		return "", fmt.Errorf("pve rebuild: detach: %w", err)
	}
	restore := func() {
		rctx := context.WithoutCancel(ctx)
		back := []map[string]string{{slot: oldVal}}
		if boot := cfg.Str("boot"); strings.Contains(boot, "order=") {
			back = append(back, map[string]string{"boot": boot}) // PVE takes a detached disk out of the order, and does not put it back
		}
		for _, params := range back {
			if up, err := s.C.SetVMConfig(rctx, node, vm.VMID, params); err == nil {
				_ = s.C.WaitTask(rctx, up)
			}
		}
		restart()
	}
	up, err = s.C.MoveDisk(ctx, node, tmpID, MoveDiskOpts{Disk: tmpSlot, TargetVMID: vm.VMID, TargetDisk: slot})
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		restore()
		return "", fmt.Errorf("pve rebuild: move disk: %w", err)
	}

	cfg, err = s.C.GetVMConfig(ctx, node, vm.VMID)
	if err != nil {
		return "", err
	}
	var del []string
	for _, d := range ParseDisks(cfg) {
		if strings.HasPrefix(d.Slot, "unused") && d.VolID == oldVol {
			del = append(del, d.Slot)
		}
	}
	var tags []string
	for _, t := range strings.Split(cfg.Str("tags"), ";") {
		if t != "" && !strings.HasPrefix(t, tagImagePref) {
			tags = append(tags, t)
		}
	}
	tags = append(tags, ImageTag(req.ImageSlug))
	up, err = s.C.SetVMConfig(ctx, node, vm.VMID, map[string]string{"tags": JoinTags(tags...), "boot": "order=" + slot}, del...)
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return "", fmt.Errorf("pve rebuild: finish: %w", err)
	}
	destroyed := "" // from here the old disk is gone, whatever fails next
	if len(del) > 0 {
		destroyed = oldVol
	}
	if oldGiB > 0 {
		if up, rerr := s.C.ResizeDisk(ctx, node, vm.VMID, slot, fmt.Sprintf("%dG", oldGiB)); rerr == nil {
			_ = s.C.WaitTask(ctx, up)
		}
	}
	if req.Reseed != nil {
		if err := req.Reseed(ctx, node, vm.VMID); err != nil {
			return destroyed, fmt.Errorf("pve rebuild: seed: %w", err)
		}
	}
	up, err = s.C.StartVM(ctx, node, vm.VMID)
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return destroyed, fmt.Errorf("pve rebuild: start: %w", err)
	}
	s.waitUnderHA(ctx, vm, "START")
	return destroyed, nil
}

// noBootDisk refuses what needs the boot disk of a VM without one (bootSlot). The portal's own servers have one.
func noBootDisk(vm *ClusterResource) error {
	return conflictf("Server %s has no boot disk: its boot order in Proxmox names none of its disks. Ask your operator to add the system disk to it", vm.Name)
}

func nodeIfOther(node, templateNode string) string {
	if node == templateNode {
		return ""
	}
	return node
}

const (
	vmidLockLease = 15 * time.Second
	vmidLockWait  = time.Minute
	vmidSeenWait  = 10 * time.Second // how long the task of an accepted create may take to write the VM's config
)

// takeVMID runs start with the next free VM id, one create of the provider at a time: NextID reserves nothing, and the
// id is free until the task start began has written the VM's config. Two creates in the same second got one id, and the task of the second
// ended with "can't lock file '/var/lock/qemu-server/lock-<id>.conf'" and its server in ERROR (#1135).
//
// ponytail: only the portal's creates wait for each other. Cluster API's provider and a person in Proxmox can still take
// the id in between, and a lock that is not to be had is no reason to refuse the create.
func (s *Service) takeVMID(ctx context.Context, start func(id int) (UPID, error)) (int, UPID, error) {
	if s.FirewallLock != nil { // any name: it is the provider's lock across API replicas
		release, acquired, err := s.FirewallLock(ctx, "pve-vmid-"+s.ServiceID, vmidLockLease, vmidLockWait)
		if err != nil || !acquired {
			slog.Warn("pve: a create asks for a VM id without the lock", "serviceId", s.ServiceID, "err", err)
		} else {
			defer release()
		}
	}
	id, err := s.C.NextID(ctx)
	if err != nil {
		return 0, "", err
	}
	up, err := start(id)
	if err != nil || s.FirewallLock == nil {
		return id, up, err
	}
	for end := time.Now().Add(vmidSeenWait); time.Now().Before(end); {
		if free, err := s.C.VMIDFree(ctx, id); err == nil && !free {
			break
		}
		if st, err := s.C.TaskStatus(ctx, up); err == nil && st.Status == "stopped" {
			break // the caller reads how it ended
		}
		if !sleepCtx(ctx, 200*time.Millisecond) {
			break
		}
	}
	return id, up, nil
}

// cloneRetry clones under a fresh vmid and waits for the clone. takeVMID keeps only the portal's creates apart, so it
// asks for another vmid when the clone is refused for a taken one or a lock (cloneRefused), and when its task finds the
// vmid taken (vmidTaken). sourceOK (nil = not asked) says right before each clone whether vmid is still what is to be
// cloned: the lock and the retries can take minutes. accepted (nil = none) hears each vmid PVE accepted a clone under,
// before the wait. An error with a task is the caller's to clean up after: that task's clone may be there, under the
// vmid answered. An error without one made nothing.
func (s *Service) cloneRetry(ctx context.Context, node string, vmid int, o CloneOpts, sourceOK func(context.Context) error, accepted func(vmid int) error) (int, UPID, error) {
	for attempt := 0; ; attempt++ {
		var gone error
		id, up, err := s.takeVMID(ctx, func(id int) (UPID, error) {
			if sourceOK != nil {
				if gone = sourceOK(ctx); gone != nil {
					return "", gone
				}
			}
			o.NewID = id
			return s.C.CloneVM(ctx, node, vmid, o)
		})
		if err != nil {
			if gone == nil && cloneRefused(err) && cloneAgain(ctx, attempt, o, err) {
				continue
			}
			return 0, "", err
		}
		if accepted != nil {
			if err := accepted(id); err != nil {
				return id, up, fmt.Errorf("record its vmid: %w", err)
			}
		}
		if err = s.C.WaitTask(ctx, up); vmidTaken(err, id) {
			if cloneAgain(ctx, attempt, o, err) {
				continue
			}
			return 0, "", err // the VM under id is another's: nothing to clean up
		}
		return id, up, err
	}
}

// Clone retries wait cloneBackoffBase doubled per attempt, up to cloneBackoffMax (variables so tests can shrink them).
var cloneBackoffBase, cloneBackoffMax = 500 * time.Millisecond, 15 * time.Second

// cloneRefused reports a refusal the next clone attempt can get past: a vmid another create took meanwhile, or the
// template's clone lock. PVE clones one template at a time, so a burst of creates queues on that lock for as long as the
// clones ahead of it run, which can be minutes.
func cloneRefused(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already exist") || strings.Contains(msg, "can't lock")
}

// cloneAgain waits before the next clone attempt, and says why it is made: the server stays in BUILD meanwhile. The wait
// doubles per attempt up to cloneBackoffMax and is drawn between half and all of it, so a burst does not retry in step.
// Only ctx ends the retries: false when it ended.
func cloneAgain(ctx context.Context, attempt int, o CloneOpts, cause error) bool {
	slog.Warn("pve: a clone did not get its vmid or its template; it is made again under the next free vmid",
		"vmid", o.NewID, "name", o.Name, "pool", o.Pool, "attempt", attempt+1, "err", cause)
	return sleepCtx(ctx, cloneBackoff(attempt))
}

// vmidTaken reports that a clone's task ended because another VM or container has vmid. PVE finds that out before it
// writes anything, so such a task made nothing. Its texts, each whole and for this very number:
//   - the lock of the number, which a clone, a create or a restore on the same node holds while it runs;
//   - the config file of the number, on the same node ("unable to create VM");
//   - the number in the cluster's guest list (qemu-server 9.2.16 and later);
//   - the cluster file system refusing a second config of the number, the other one being on another node: how
//     qemu-server before 9.2.16 finds out, and later ones when their guest list is behind.
//
// What fails once the VM is this clone's reads "clone failed: ..." and is not this.
func vmidTaken(err error, vmid int) bool {
	var failed *TaskFailedError
	if !errors.As(err, &failed) { // a wait that failed says nothing: that task may still run
		return false
	}
	return regexp.MustCompile(fmt.Sprintf(`^(can't lock file '/var/lock/qemu-server/lock-%[1]d\.conf' - got timeout`+
		`|unable to create VM %[1]d: config file already exists`+
		`|(VM|CT) %[1]d already exists( on node '[^']+')?`+
		`|close \(rename\) atomic file '/etc/pve/nodes/[^/']+/qemu-server/%[1]d\.conf' failed: File exists)$`, vmid)).MatchString(strings.TrimSpace(failed.ExitStatus))
}

func cloneBackoff(attempt int) time.Duration {
	d := cloneBackoffMax
	if attempt < 20 {
		d = min(cloneBackoffBase<<attempt, cloneBackoffMax)
	}
	return d/2 + rand.N(d/2+1)
}

// BootDiskGiB is the size of the boot disk in a VM or template config, rounded up; 0 when the config names none.
func BootDiskGiB(cfg VMConfig) int {
	for _, d := range ParseDisks(cfg) {
		if d.Boot {
			return d.SizeGiB
		}
	}
	return 0
}
