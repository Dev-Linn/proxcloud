package pve

// seed.go — the NoCloud seed of a server with user-data, vendor-data or instance metadata. PVE's own
// cloud-init drive cannot carry those: its only input is cicustom snippets, and snippets cannot be
// uploaded through the API. So the platform writes the seed itself, one of two ways:
//
//   - URL: smbios1 serial "ds=nocloud;s=<url>", the platform serves the files (per-VM token). Only
//     on a vnet with DHCP. cloud-init fetches a URL seed in its network stage, and until then the
//     only network config it has is the fallback (DHCP on the first NIC); a seed URL also makes the
//     local stage give up on any CD (lab-verified on cloud-init 25.1), so a static address cannot
//     come from anywhere else.
//   - ISO: a cidata CD in the VM's PVE cloud-init slot. Needs no network, so it carries the address
//     of a vnet without DHCP, and it is the fallback where the API is not reachable from tenants.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// SeedISOPrefix names a platform-written seed CD on storage.
const SeedISOPrefix = "pcseed-"

// RootLoginSSHDDropIn and RootLoginSSHDConfig let root log in over SSH with the password or key of a create whose
// login user is root. The drop-in sorts before every other in sshd_config.d (cloud-init writes 50-cloud-init.conf),
// and sshd uses the first value of an option it reads.
const (
	RootLoginSSHDDropIn = "/etc/ssh/sshd_config.d/00-proxcloud-root-login.conf"
	RootLoginSSHDConfig = "PermitRootLogin yes\n"
)

// SeedSpec is what a seed says about one server.
type SeedSpec struct {
	InstanceID string
	Hostname   string
	UserData   string
	// OperatorVendorData is the provider's own vendor-data (cloud-config or a script).
	OperatorVendorData string
	// PasswordHash is a crypt(3) hash for LoginUser, or for the image's default user when that is empty.
	PasswordHash string
	// LoginUser is a sudo user to create next to the image's default one.
	LoginUser string
	SSHKeys   string // authorized_keys lines
	Metadata  map[string]string
	// Network is the rendered network-config ("" = none: DHCP on the first NIC).
	Network string
}

// Seed is the rendered NoCloud file set.
type Seed struct {
	MetaData      string
	UserData      string
	VendorData    string
	NetworkConfig string
}

// Files lists the non-empty parts in the shape BuildSeedISO takes.
func (s Seed) Files() map[string]string {
	out := map[string]string{"meta-data": s.MetaData, "user-data": s.UserData}
	if s.VendorData != "" {
		out["vendor-data"] = s.VendorData
	}
	if s.NetworkConfig != "" {
		out["network-config"] = s.NetworkConfig
	}
	return out
}

// RenderSeed renders the file set. JSON is valid YAML, which is what cloud-init reads meta-data,
// network-config and the body of a cloud-config as, and it leaves nothing for user input to break
// out of. The platform's own settings travel in vendor-data: on the same key a tenant's user-data
// wins, which is what a tenant setting their own password expects.
// Instance metadata sits under "meta" so a tenant key can never set instance-id, dsmode or seedfrom.
func RenderSeed(spec SeedSpec) (Seed, error) {
	meta := map[string]any{"instance-id": spec.InstanceID, "local-hostname": spec.Hostname}
	if len(spec.Metadata) > 0 {
		meta["meta"] = spec.Metadata
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return Seed{}, err
	}
	out := Seed{MetaData: string(raw), UserData: spec.UserData, NetworkConfig: spec.Network}
	if out.UserData == "" {
		// cloud-init requires the file; an empty cloud-config is the no-op.
		out.UserData = "#cloud-config\n{}\n"
	}
	// Later boots re-read the seed for its network: a public NIC attached after create needs it,
	// and a new instance-id would re-run the tenant's user-data.
	cc := map[string]any{"manage_etc_hosts": true, "updates": map[string]any{"network": map[string]any{"when": []string{"boot"}}}}
	if spec.PasswordHash != "" {
		cc["ssh_pwauth"] = true
		if spec.LoginUser != "" {
			cc["users"] = []any{"default", map[string]any{
				"name": spec.LoginUser, "lock_passwd": false, "shell": "/bin/bash",
				"sudo": "ALL=(ALL) NOPASSWD:ALL", "hashed_passwd": spec.PasswordHash,
			}}
		} else {
			cc["password"] = spec.PasswordHash
			cc["chpasswd"] = map[string]any{"expire": false}
		}
	}
	// root login with a password: every published image (Ubuntu, Debian, Arch) includes
	// /etc/ssh/sshd_config.d/*.conf before its defaults, and OpenSSH's first value wins. The drop-in's name
	// sorts before cloud-init's own 50-cloud-init.conf, so it beats PermitRootLogin prohibit-password.
	// It is written by a vendor-data script part, not write_files/runcmd: cloud-init merges user-data lists
	// before vendor-data first-list-wins, so a tenant user-data with its own write_files or runcmd would
	// otherwise drop it. disable_root: false keeps cloud-init's cc_ssh from wrapping root's authorized_keys
	// in a forced command.
	rootScript := ""
	if spec.LoginUser == "root" {
		cc["disable_root"] = false
		if spec.PasswordHash != "" {
			rootScript = rootLoginScript()
		}
	}
	if keys := splitKeys(spec.SSHKeys); len(keys) > 0 {
		cc["ssh_authorized_keys"] = keys
	}
	raw, err = json.Marshal(cc)
	if err != nil {
		return Seed{}, err
	}
	platform := "#cloud-config\n" + string(raw) + "\n"
	if strings.TrimSpace(spec.OperatorVendorData) == "" && rootScript == "" {
		out.VendorData = platform
		return out, nil
	}
	out.VendorData, err = multipartVendorData(platform, spec.OperatorVendorData, rootScript)
	return out, err
}

// rootLoginScript is a vendor-data script part (scripts_vendor): it writes the drop-in and reloads sshd,
// and cloud-init runs it whatever the tenant's user-data lists say. Fixed constants only, idempotent, and
// the reload tolerates either unit name or none, so it never fails the boot.
func rootLoginScript() string {
	return "#!/bin/sh\n" +
		"mkdir -p /etc/ssh/sshd_config.d\n" +
		"cat > '" + RootLoginSSHDDropIn + "' <<'EOF'\n" + RootLoginSSHDConfig + "EOF\n" +
		"chmod 0644 '" + RootLoginSSHDDropIn + "'\n" +
		"systemctl try-reload-or-restart ssh 2>/dev/null || systemctl try-reload-or-restart sshd 2>/dev/null || true\n"
}

func splitKeys(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// multipartVendorData joins the platform's cloud-config, the operator's vendor-data (when set) and an
// optional platform script part in the one file cloud-init reads: a MIME multipart, which it processes
// for vendor-data like for user-data. A script part runs in scripts_vendor, apart from user-data lists.
func multipartVendorData(platform, operator, script string) (string, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	type mimePart struct{ typ, name, content string }
	parts := []mimePart{{"text/cloud-config", "platform.cfg", platform}}
	if strings.TrimSpace(operator) != "" {
		opType := "text/x-shellscript"
		if strings.HasPrefix(strings.TrimSpace(operator), "#cloud-config") {
			opType = "text/cloud-config"
		}
		parts = append(parts, mimePart{opType, "operator", operator})
	}
	if script != "" {
		parts = append(parts, mimePart{"text/x-shellscript", "platform-root-login.sh", script})
	}
	for _, p := range parts {
		part, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Type":        {p.typ},
			"Content-Disposition": {`attachment; filename="` + p.name + `"`},
		})
		if err != nil {
			return "", err
		}
		if _, err := part.Write([]byte(p.content)); err != nil {
			return "", err
		}
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return "Content-Type: multipart/mixed; boundary=\"" + w.Boundary() + "\"\nMIME-Version: 1.0\n\n" + body.String(), nil
}

// RenderNetworkConfig renders a version 1 network-config from a VM's netN + ipconfigN keys, the same
// shape PVE writes on its own drive. "" when every NIC is plain DHCP on net0 alone: that is
// cloud-init's fallback, and a URL seed answering 404 keeps it.
func RenderNetworkConfig(cfg VMConfig, dns []string) (string, error) {
	keys := nicKeys(cfg)
	slices.SortFunc(keys, func(a, b string) int {
		x, _ := strconv.Atoi(a[3:])
		y, _ := strconv.Atoi(b[3:])
		return x - y
	})
	var entries []any
	plain := true
	for _, key := range keys {
		idx := key[3:]
		ipcfg := cfg.Str("ipconfig" + idx)
		sub := map[string]any{"type": "dhcp4"}
		if addr, gw := ipconfigStatic(ipcfg); addr != "" {
			sub = map[string]any{"type": "static", "address": addr}
			if gw != "" {
				sub["gateway"] = gw
			}
			plain = false
		}
		if key != "net0" {
			plain = false
		}
		mac := nicMAC(cfg.Str(key))
		if mac == "" {
			return "", fmt.Errorf("pve: %s has no MAC address yet", key)
		}
		entries = append(entries, map[string]any{
			"type": "physical", "name": "eth" + idx, "mac_address": strings.ToLower(mac),
			"subnets": []any{sub},
		})
	}
	if plain {
		return "", nil
	}
	if len(dns) > 0 {
		entries = append(entries, map[string]any{"type": "nameserver", "address": dns})
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "config": entries})
	return string(raw), err
}

// ipconfigStatic returns the static CIDR and gateway of an ipconfigN value.
func ipconfigStatic(val string) (addr, gw string) {
	for _, p := range strings.Split(val, ",") {
		if v, ok := strings.CutPrefix(p, "ip="); ok && v != "dhcp" && v != "manual" {
			addr = v
		}
		if v, ok := strings.CutPrefix(p, "gw="); ok {
			gw = v
		}
	}
	return addr, gw
}

var nicMACRe = regexp.MustCompile(`(?i)\b(?:virtio|e1000|e1000e|rtl8139|vmxnet3)=([0-9a-f:]{17})\b`)

func nicMAC(val string) string {
	if m := nicMACRe.FindStringSubmatch(val); m != nil {
		return m[1]
	}
	return ""
}

// SeedSerial is the smbios1 serial of a URL seed.
func SeedSerial(seedURL string) string { return "ds=nocloud;s=" + seedURL }

// smbiosWithSerial sets the serial of an smbios1 value, keeping the rest (the uuid above all).
func smbiosWithSerial(val, serial string) string {
	v := smbiosWithoutSerial(val)
	if v != "" {
		v += ","
	}
	return v + "base64=1,serial=" + base64.StdEncoding.EncodeToString([]byte(serial))
}

func smbiosWithoutSerial(val string) string {
	var keep []string
	for _, p := range strings.Split(val, ",") {
		if p != "" && !strings.HasPrefix(p, "serial=") && !strings.HasPrefix(p, "base64=") {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, ",")
}

// cloudInitSlot finds the CD slot of a VM's cloud-init drive (PVE's own or a seed CD).
func cloudInitSlot(cfg VMConfig) string {
	for _, slot := range []string{"ide0", "ide1", "ide2", "ide3", "scsi1", "scsi30", "sata0"} {
		v := cfg.Str(slot)
		if strings.Contains(v, "cloudinit") || strings.Contains(v, "iso/"+SeedISOPrefix) {
			return slot
		}
	}
	return ""
}

// freeSeedSlot is the slot a seed drive goes on when the VM has none (cloudInitSlot): ide2, in place of another CD too,
// else the first empty slot cloudInitSlot looks at. scsi1 is left to volumes. A disk is never replaced: "" = no room.
func freeSeedSlot(cfg VMConfig) string {
	if strings.Contains(cfg.Str("ide2"), "media=cdrom") {
		return "ide2"
	}
	for _, slot := range []string{"ide2", "ide0", "ide1", "ide3", "sata0", "scsi30"} {
		if cfg.Str(slot) == "" {
			return slot
		}
	}
	return ""
}

// seedVolOf returns the volid of a VM's seed CD ("" = none).
func seedVolOf(cfg VMConfig) string {
	v := cfg.Str(cloudInitSlot(cfg))
	if !strings.Contains(v, "iso/"+SeedISOPrefix) {
		return ""
	}
	vol, _, _ := strings.Cut(v, ",")
	return vol
}

// PickSeedStorage is the storage a seed CD goes on for a VM on node: the configured one, else the
// first active iso storage there, shared ones first (a CD on node-local storage blocks migration).
func PickSeedStorage(caps map[string]StorageCapability, node, configured string) string {
	if configured != "" {
		return configured
	}
	var names []string
	for name := range caps {
		names = append(names, name)
	}
	slices.Sort(names)
	best := ""
	for _, name := range names {
		c := caps[name]
		if !c.HasContent("iso") || !c.Nodes[node].Active {
			continue
		}
		if c.Shared {
			return name
		}
		if best == "" {
			best = name
		}
	}
	return best
}

// AttachSeedISO uploads a seed CD to storage and puts it in the VM's cloud-init slot in place of the
// drive that was there (two cidata CDs would make the pick arbitrary). The VM must be stopped for the
// new CD to count at the next start; a CD already there is deleted. Returns the new volid.
func (s *Service) AttachSeedISO(ctx context.Context, node string, vmid int, storage string, seed Seed, artifact ...SeedArtifact) (string, error) {
	if s.SeedArtifacts == nil || len(artifact) != 1 {
		return "", fmt.Errorf("server seed artifact journal is not configured")
	}
	var volume string
	err := s.SeedArtifacts.Locked(ctx, s.ServiceID, func(ctx context.Context) error {
		a := artifact[0]
		a.ServiceID, a.Node, a.ServerID = s.ServiceID, node, strconv.Itoa(vmid)
		prepared, err := s.SeedArtifacts.Prepare(ctx, s.C, a, storage)
		if err != nil {
			return err
		}
		volume = prepared.Volume
		return s.attachSeedISO(ctx, node, vmid, storage, seed, prepared)
	})
	return volume, err
}

func (s *Service) attachSeedISO(ctx context.Context, node string, vmid int, storage string, seed Seed, artifact *SeedArtifact) error {
	iso, err := BuildSeedISO(seed.Files())
	if err != nil {
		return err
	}
	// The VM's config, and the slot for the CD: that of its cloud-init drive, else a free one. Both are asked again once the
	// CD is uploaded: another server can have taken the number by then, or a disk the slot. No write to that VM was asked
	// for, so the outcome is known: the artifact does not keep a later seed of the number waiting for an operator.
	// freed is the slot a dropped cloud-init drive left, which can be one freeSeedSlot does not offer (scsi1).
	current := func(freed string) (cfg VMConfig, slot string, err error) {
		if cfg, err = s.VMConfigOf(ctx, node, vmid, artifact.VMUUID); err == nil {
			if slot = freed; slot == "" || cfg.Str(slot) != "" {
				slot = cmp.Or(cloudInitSlot(cfg), freeSeedSlot(cfg))
			}
			if slot == "" {
				err = errNoSeedSlot
			}
		}
		if errors.Is(err, ErrOtherVM) || errors.Is(err, errNoSeedSlot) {
			err = errors.Join(err, s.SeedArtifacts.mutation(ctx, artifact, false))
		}
		return cfg, slot, err
	}
	if _, _, err := current(""); err != nil {
		return err
	}
	_, name, _, _, _ := ownedSeedVolume(artifact.Volume)
	if err := s.SeedArtifacts.mutation(ctx, artifact, true); err != nil {
		return err
	}
	up, err := s.C.UploadISO(ctx, node, storage, name, iso)
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return fmt.Errorf("pve seed: upload: %w", err)
	}
	if err := s.SeedArtifacts.status(ctx, artifact, "uploaded", "", nil); err != nil {
		return err
	}
	cfg, slot, err := current("")
	if err != nil {
		return err
	}
	old := seedVolOf(cfg)
	if cloudInitSlot(cfg) != "" && old == "" {
		up, err := s.C.SetVMConfig(ctx, node, vmid, map[string]string{"digest": cfg.Str("digest")}, slot)
		if err == nil {
			err = seedTaskID(up, node)
		}
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		if err != nil {
			return fmt.Errorf("pve seed: drop cloud-init drive: %w", err)
		}
		cfg, slot, err = current(slot)
		if err != nil {
			return err
		}
	}
	up, err = s.C.SetVMConfig(ctx, node, vmid, map[string]string{slot: artifact.Volume + ",media=cdrom", "digest": cfg.Str("digest")})
	if err == nil {
		err = seedTaskID(up, node)
	}
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return fmt.Errorf("pve seed: attach outcome needs reconciliation: %w", err)
	}
	cfg, err = s.C.GetVMConfig(ctx, node, vmid)
	if err != nil || !seedMentions(map[string]any(cfg), name) {
		return fmt.Errorf("pve seed: attached CD could not be verified")
	}
	if err := s.SeedArtifacts.Attached(ctx, artifact); err != nil {
		return err
	}
	if old != "" {
		s.dropUnattachedSeed(ctx, node, old)
	}
	return nil
}

var errNoSeedSlot = conflictf("The server has a disk on every slot its start-up data could go on. Move a disk from an ide or sata slot to a scsi slot in Proxmox first")

// dropUnattachedSeed requests cleanup of a superseded CD. Its independent
// artifact journal survives a failed active-seed save and the sync retries it.
func (s *Service) dropUnattachedSeed(ctx context.Context, node, volid string) {
	if err := s.DeleteSeedVolume(ctx, node, volid); err != nil {
		slog.Error("seed CD left on storage with its user-data", "volume", volid, "err", err)
	}
}

// ErrOtherVM: the vmid holds another VM than the one asked for.
var ErrOtherVM = errors.New("pve: the vmid holds another VM now")

// VMConfigOf is the config of vmid while it holds the VM of the SMBIOS uuid ("" = whichever it holds), and ErrOtherVM
// once it holds another one. A write that sends the config's digest with it changes no other VM.
func (s *Service) VMConfigOf(ctx context.Context, node string, vmid int, uuid string) (VMConfig, error) {
	cfg, err := s.C.GetVMConfig(ctx, node, vmid)
	if err == nil && uuid != "" && vmConfigUUID(cfg) != uuid {
		return nil, ErrOtherVM
	}
	return cfg, err
}

// SetSeedURL points the smbios1 serial of the VM of uuid ("" = not checked) at a URL seed and drops PVE's drive, whose
// user-data the URL seed replaces anyway.
func (s *Service) SetSeedURL(ctx context.Context, node string, vmid int, uuid, seedURL string) error {
	if u, err := url.Parse(seedURL); err != nil || u.Host == "" {
		return fmt.Errorf("pve seed: invalid url %q", seedURL)
	}
	cfg, err := s.VMConfigOf(ctx, node, vmid, uuid)
	if err != nil {
		return err
	}
	var del []string
	if slot := cloudInitSlot(cfg); slot != "" {
		del = []string{slot}
	}
	up, err := s.C.SetVMConfig(ctx, node, vmid, map[string]string{
		"smbios1": smbiosWithSerial(cfg.Str("smbios1"), SeedSerial(seedURL)),
		"digest":  cfg.Str("digest"),
	}, del...)
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// DeleteSeedVolume is the ONLY seed-file destructive entry point. Neither an
// upload permission nor an empty filtered inventory authorizes erasing a CD.
// Callers retain active seed/rebuild data on any error, including pending cleanup.
func (s *Service) DeleteSeedVolume(ctx context.Context, node, volid string) error {
	if s.SeedArtifacts == nil {
		return fmt.Errorf("%w: seed artifact journal is unavailable", ErrSeedCleanupPending)
	}
	return s.SeedArtifacts.Locked(ctx, s.ServiceID, func(ctx context.Context) error {
		a, err := s.SeedArtifacts.artifact(ctx, s.ServiceID, volid)
		if err != nil {
			return err
		}
		if a.State == "deleted" || a.State == "emptied" {
			return nil
		}
		pending := func(reason string, absent *time.Time) error {
			if err := s.SeedArtifacts.status(ctx, a, "cleanup-pending", reason, absent); err != nil {
				return err
			}
			return fmt.Errorf("%w: %s", ErrSeedCleanupPending, reason)
		}
		unknown, err := s.SeedArtifacts.ServerMutationUnknown(ctx, s.ServiceID, a.ServerID)
		if err != nil {
			return err
		}
		if unknown {
			return pending("a seed mutation on this VMID is unknown; operator reconciliation required", nil)
		}
		pinned, err := s.SeedArtifacts.recoveryPinned(ctx, s.ServiceID, a.ServerID)
		if err != nil {
			return err
		}
		if pinned {
			return pending("provider backup/restore recovery pin retains all seed artifacts; operator archive/task reconciliation required", nil)
		}
		if a.MutationPending {
			return pending("PVE mutation outcome is unknown; operator task reconciliation required", nil)
		}
		if a.Cluster == "" || a.Backing == "" {
			return pending("original cluster/storage identity was not available; operator inspection required", nil)
		}
		if s.SeedReader == nil {
			return pending("configure the separate global seed inventory reader; plaintext CD retained", nil)
		}
		if err := s.SeedReader.SeedReferences(ctx, s.C, a); err != nil {
			// A known attached artifact remains live (not a cleanup backlog).
			if a.State == "attached" && strings.HasPrefix(err.Error(), "seed remains referenced") {
				return fmt.Errorf("%w: %s", ErrSeedCleanupPending, err)
			}
			return pending(err.Error(), nil)
		}
		now := time.Now().UTC()
		if a.NoRefsAt == nil {
			return pending("awaiting a second complete reference scan (24-hour orphan grace)", &now)
		}
		if now.Sub(*a.NoRefsAt) < 24*time.Hour {
			return pending("awaiting the 24-hour orphan grace", a.NoRefsAt)
		}
		// A second fresh scan immediately before mutation; cooperative product
		// writes hold this same lock. External privileged writes are trusted ops.
		if err := s.SeedReader.SeedReferences(ctx, s.C, a); err != nil {
			return pending(err.Error(), nil)
		}
		storage, name, _, _, _ := ownedSeedVolume(volid)
		for _, n := range s.seedNodes(ctx, a.Node, storage) {
			// Journal before asynchronous mutations too. An uncertain worker must
			// not be retried against an ISO it may have begun deleting/uploading.
			if err := s.SeedArtifacts.mutation(ctx, a, true); err != nil {
				return err
			}
			err := s.C.DeleteStorageVolume(ctx, n, storage, "iso/"+name)
			if err == nil || IsNotFound(err) {
				return s.SeedArtifacts.status(ctx, a, "deleted", "", nil)
			}
			if !IsForbidden(err) {
				return pending("PVE delete outcome is unknown; operator task reconciliation required", nil)
			}
			// A denied DELETE cannot have started a worker. Only then may the
			// lower-privilege overwrite fallback run after another reference scan.
			if err := s.SeedReader.SeedReferences(ctx, s.C, a); err != nil {
				if e := s.SeedArtifacts.mutation(ctx, a, false); e != nil {
					return e
				}
				return pending(err.Error(), nil)
			}
			if err := s.emptySeedVolume(ctx, n, storage, name); err == nil {
				return s.SeedArtifacts.status(ctx, a, "emptied", "empty stub retained; physical removal needs Datastore.Allocate", nil)
			} else if IsForbidden(err) {
				if e := s.SeedArtifacts.mutation(ctx, a, false); e != nil {
					return e
				}
				return pending("PVE denied both removal and overwrite of the owned seed CD", a.NoRefsAt)
			}
			return pending("PVE overwrite outcome is unknown; operator task reconciliation required", nil)
		}
		return pending("no node can reach the seed storage", a.NoRefsAt)
	})
}

// seedNodes lists the nodes to reach a seed store from: the given one first, then for a shared store the others online.
func (s *Service) seedNodes(ctx context.Context, node, storage string) []string {
	out := []string{node}
	caps, err := s.C.DetectStorage(ctx)
	if err != nil || !caps[storage].Shared {
		return out
	}
	nodes, err := s.C.Nodes(ctx)
	if err != nil {
		return out
	}
	for _, n := range nodes {
		if n.Node != node && n.Status == "online" {
			out = append(out, n.Node)
		}
	}
	return out
}

func (s *Service) emptySeedVolume(ctx context.Context, node, storage, name string) error {
	empty, err := BuildSeedISO(nil)
	if err != nil {
		return err
	}
	up, err := s.C.UploadISO(ctx, node, storage, name, empty)
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// seedTaskID is narrower than WaitTask: seed upload/config/delete endpoints
// are asynchronous. A malformed/missing 200 response is an unknown mutation,
// never a synchronous no-op that can clear the durable in-flight fence.
func seedTaskID(up UPID, node string) error {
	parts := strings.Split(string(up), ":")
	if len(parts) != 9 || parts[0] != "UPID" || parts[1] != node || parts[5] == "" || parts[8] != "" {
		return fmt.Errorf("pve seed: missing or invalid asynchronous task identity")
	}
	return nil
}

// seedUploadTaskID cannot require the requested storage node: PVE's upload
// handler runs imgcopy on the API-entry node and scp's to another target node.
// WaitTask follows the node reported by this authenticated response. Config and
// content-delete endpoints retain their target-node checks in seedTaskID.
func seedUploadTaskID(up UPID) error {
	if up.Node() == "" {
		return fmt.Errorf("pve seed: missing or invalid upload task identity")
	}
	if err := seedTaskID(up, up.Node()); err != nil {
		return err
	}
	if strings.Split(string(up), ":")[5] != "imgcopy" {
		return fmt.Errorf("pve seed: unexpected upload task type")
	}
	return nil
}

// NodeDNS lists the DNS servers the node resolves through: what PVE's own drive tells a guest
// whose VM sets none.
func (c *Client) NodeDNS(ctx context.Context, node string) ([]string, error) {
	var d struct {
		DNS1 string `json:"dns1"`
		DNS2 string `json:"dns2"`
		DNS3 string `json:"dns3"`
	}
	if err := c.get(ctx, "/nodes/"+node+"/dns", nil, &d); err != nil {
		return nil, err
	}
	var out []string
	for _, v := range []string{d.DNS1, d.DNS2, d.DNS3} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

// GuestDNS lists the DNS servers a server's cloud-init is given: the VM's own nameserver, which a clone takes over from
// its template, else the node's. In the order set: a guest asks its first DNS server first. Proxmox's own drive splits
// at spaces only, but the field also takes commas and semicolons, and a seed must not carry "a,b" as one address.
func (c *Client) GuestDNS(ctx context.Context, node string, cfg VMConfig) ([]string, error) {
	own := strings.FieldsFunc(cfg.Str("nameserver"), func(r rune) bool { return unicode.IsSpace(r) || r == ',' || r == ';' })
	if len(own) > 0 {
		return own, nil
	}
	return c.NodeDNS(ctx, node)
}

// SeedDNS lists the DNS servers for a server's seed. With DHCP on the first NIC the VM's own nameserver is left out, so
// that it does not compete with the lease.
func (c *Client) SeedDNS(ctx context.Context, node string, cfg VMConfig) ([]string, error) {
	if addr, _ := ipconfigStatic(cfg.Str("ipconfig0")); addr == "" {
		return c.NodeDNS(ctx, node)
	}
	return c.GuestDNS(ctx, node, cfg)
}

// UploadISO stores a file on an iso-capable storage (POST .../upload, multipart). Needs
// Datastore.AllocateTemplate there. Returns the UPID of the copy.
func (c *Client) UploadISO(ctx context.Context, node, storage, filename string, data []byte) (UPID, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("content", "iso"); err != nil {
		return "", err
	}
	part, err := w.CreateFormFile("filename", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	var upid UPID
	path := "/nodes/" + node + "/storage/" + url.PathEscape(storage) + "/upload"
	err = c.doBody(ctx, "POST", path, &body, w.FormDataContentType(), &upid)
	if err == nil {
		err = seedUploadTaskID(upid)
	}
	return upid, err
}

// DeleteStorageVolume removes a volume from a storage (vol is the part after "storage:").
func (c *Client) DeleteStorageVolume(ctx context.Context, node, storage, vol string) error {
	up, err := c.deleteTask(ctx, "/nodes/"+node+"/storage/"+url.PathEscape(storage)+"/content/"+url.PathEscape(vol), nil)
	if err != nil {
		return err
	}
	if err := seedTaskID(up, node); err != nil {
		return err
	}
	return c.WaitTask(ctx, up) // the request only starts it: a delete that fails, fails here
}

// ServerImageSlug reads the image slug out of a cached server row's data ("" = unknown).
func ServerImageSlug(data map[string]any) string {
	srv, _ := data["server"].(map[string]any)
	img, _ := srv["image"].(map[string]any)
	s, _ := img["id"].(string)
	return s
}
