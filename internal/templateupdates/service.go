package templateupdates

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// ThirdPartyGitHub is the thirdPartyIntegration type that holds the PAT
// (secret.token, encrypted at rest, write-only).
const ThirdPartyGitHub = "GitHub"

// TokenSource returns the decrypted PAT of the GitHub integration ("" = not configured).
type TokenSource func(ctx context.Context) (token string, integrationID string, err error)

// ProviderView is what discovery needs from a cloud provider (no secrets).
type ProviderView struct {
	ID, Name string
	// Templates are the cluster's qemu template rows in pool pc-templates (nil when unreachable).
	Templates []pve.ClusterResource
	Error     string
	// Sandbox template images (sandbox providers only): template name → image ref.
	SandboxImages map[string]string
}

// Service is the admin-facing façade.
type Service struct {
	Token     TokenSource
	Options   Options // registry/API overrides (tests); zero in production
	Jobs      *durablejobs.Store
	DB        *pgdoc.DB
	Receipts  PGReceipts
	Smokes    PGSmokes
	VMEnabled bool // PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED: the executor runs only when set
	// SandboxEnabled is PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED: the sandbox mirror runner and its endpoints.
	SandboxEnabled bool
	Sandbox        PGSandbox
	// Catalog is the signed VM catalog reader (docs/template-updates.md,
	// "Catalog reader"): discovery offers the built-in lines' images from it
	// when a verified catalog exists, and falls back to the v0.15.1 path
	// otherwise. Nil = mode "off" with no reader (the panel answers "off").
	Catalog     *CatalogReader
	mu          sync.Mutex
	cache       *discoveryCache
	lookup      uint64 // sequence assigned before reading the integration
	writer      uint64 // newest miss or invalidation; cache hits never supersede a refresh
	newRegistry func(token string) (Registry, error)
	now         func() time.Time // nil = time.Now (tests step it)
}

type discoveryCache struct {
	at      time.Time
	vm      []VMLine
	sandbox []SandboxRow
	key     discoveryKey
	// fromCatalog marks rows built from a verified catalog: the catalog's
	// decisions can change what is offered, so such a row is never reused
	// without re-reading the catalog state.
	fromCatalog bool
}

// The integration can be edited in place. Do not retain its token in the cache.
type discoveryKey struct {
	names, integrationID string
	fingerprint          [sha256.Size]byte
}

// SetRegistryFactory replaces the GitHub/GHCR client with another Registry built from the token (integration tests
// with a fake registry). Production never calls it.
func (s *Service) SetRegistryFactory(f func(token string) (Registry, error)) { s.newRegistry = f }

// ErrNotConfigured surfaces as "configure the GitHub integration" (HTTP 409).
var ErrNotConfigured = errors.New("configure the GitHub integration (a classic personal access token with read:packages) first")

func (s *Service) integration(ctx context.Context) (string, string, error) {
	tok, id, err := s.Token(ctx)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(tok) == "" {
		return "", "", ErrNotConfigured
	}
	return tok, id, nil
}

// Client builds a GitHub client from the integration's current token.
func (s *Service) Client(ctx context.Context) (*Client, error) {
	tok, _, err := s.integration(ctx)
	if err != nil {
		return nil, err
	}
	return NewClient(tok, s.Options)
}

func (s *Service) registry(ctx context.Context) (Registry, *Client, error) {
	tok, _, err := s.integration(ctx)
	if err != nil {
		return nil, nil, err
	}
	return s.registryFor(tok)
}

func (s *Service) registryFor(tok string) (Registry, *Client, error) {
	if s.newRegistry != nil {
		r, err := s.newRegistry(tok)
		return r, nil, err
	}
	c, err := NewClient(tok, s.Options)
	if err != nil {
		return nil, nil, err
	}
	return c, c, nil
}

// Status is the GitHub integration state shown on the page.
type Status struct {
	Configured    bool       `json:"configured"`
	IntegrationID string     `json:"integrationId,omitempty"`
	Login         string     `json:"login,omitempty"`
	Scopes        []string   `json:"scopes,omitempty"`
	RateLimit     *RateLimit `json:"rateLimit,omitempty"`
	Error         string     `json:"error,omitempty"`
	VMEnabled     bool       `json:"vmUpdatesEnabled"`
	SandboxMirror bool       `json:"sandboxMirrorEnabled"`
}

// GetStatus validates the stored token live (one GET /user).
func (s *Service) GetStatus(ctx context.Context) Status {
	st := Status{VMEnabled: s.VMEnabled, SandboxMirror: s.SandboxEnabled}
	tok, id, err := s.Token(ctx)
	st.IntegrationID = id
	if err != nil {
		st.Error = "could not read the GitHub integration"
		return st
	}
	if tok == "" {
		return st
	}
	st.Configured = true
	c, err := NewClient(tok, s.Options)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	u, err := c.Validate(ctx)
	if err != nil {
		st.Error = err.Error()
		st.RateLimit = c.LastRateLimit()
		return st
	}
	st.Login, st.Scopes, st.RateLimit = u.Login, u.Scopes, c.LastRateLimit()
	return st
}

// ValidateToken is the save-time check of a new PAT (never stored if it fails).
func ValidateToken(ctx context.Context, token string, o Options) (*User, error) {
	c, err := NewClient(token, o)
	if err != nil {
		return nil, err
	}
	return c.Validate(ctx)
}

// Discovery is the page payload.
type Discovery struct {
	VM        []VMLine         `json:"vm"`
	Sandbox   []SandboxRow     `json:"sandbox"`
	CheckedAt time.Time        `json:"checkedAt"`
	RateLimit *RateLimit       `json:"rateLimit,omitempty"`
	Providers []ProviderStatus `json:"providers"`
}

// ProviderStatus reports a provider whose installed state could not be read.
type ProviderStatus struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}

// cacheTTL keeps repeated page loads from spending the rate limit.
const cacheTTL = 2 * time.Minute

// A slow settings read may finish after a newer request has already filled the cache.
// Only a miss or invalidation claims the right to replace that entry.
func (s *Service) beginDiscoveryWrite(lookup uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lookup > s.writer {
		s.writer = lookup
		s.cache = nil
	}
}

// Discover lists the newest artifacts and merges the installed/pinned state of providers.
func (s *Service) Discover(ctx context.Context, providers []ProviderView, sandboxNames []string, refresh bool) (*Discovery, error) {
	s.mu.Lock()
	s.lookup++
	lookup := s.lookup
	s.mu.Unlock()

	// The same configuration snapshot must select both the cache entry and the registry.
	tok, id, err := s.integration(ctx)
	if err != nil {
		s.beginDiscoveryWrite(lookup)
		return nil, err
	}
	sandboxNames = slices.Clone(sandboxNames)
	sort.Strings(sandboxNames)
	key := discoveryKey{names: strings.Join(sandboxNames, ","), integrationID: id, fingerprint: sha256.Sum256([]byte(tok))}
	var vm []VMLine
	var sb []SandboxRow
	var rl *RateLimit
	var checkedAt time.Time
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	s.mu.Lock()
	c := s.cache
	s.mu.Unlock()
	// The catalog state (and with it the offered lines of an approved entry)
	// is resolved even on a cache hit: a decision written by another replica
	// must not hide behind this cache. With no verified catalog the read is a
	// cheap local check, the cache still saves the registry calls.
	var sel catalogSelection
	if s.Catalog != nil {
		if sel, err = s.Catalog.read(ctx, refresh); err != nil {
			s.beginDiscoveryWrite(lookup)
			return nil, err
		}
	}
	if c != nil && !refresh && c.key == key && now().Sub(c.at) < cacheTTL && (s.Catalog == nil || sel.document == nil || !c.fromCatalog) {
		vm, sb, checkedAt = cloneVM(c.vm), cloneSB(c.sandbox), c.at
	} else {
		// A failed explicit refresh must not silently restore the previous list.
		s.beginDiscoveryWrite(lookup)
		reg, client, err := s.registryFor(tok)
		if err != nil {
			return nil, err
		}
		if vm, err = sel.discoverVM(ctx, reg, PortalVersion); err != nil {
			return nil, err
		}
		if sb, err = DiscoverSandbox(ctx, reg, sandboxNames); err != nil {
			return nil, err
		}
		if client != nil {
			rl = client.LastRateLimit()
		}
		checkedAt = now()
		entry := &discoveryCache{at: checkedAt, vm: cloneVM(vm), sandbox: cloneSB(sb), key: key, fromCatalog: sel.document != nil}
		s.mu.Lock()
		if lookup == s.writer {
			s.cache = entry
		}
		s.mu.Unlock()
	}
	out := &Discovery{VM: vm, Sandbox: sb, CheckedAt: checkedAt.UTC(), RateLimit: rl, Providers: []ProviderStatus{}}
	for _, p := range providers {
		out.Providers = append(out.Providers, ProviderStatus{ID: p.ID, Name: p.Name, Error: p.Error})
	}
	MergeInstalled(out, providers)
	if s.Receipts.DB != nil {
		blocked, err := s.Receipts.BlockedSet(ctx)
		if err != nil {
			return nil, err
		}
		MarkWithdrawn(out, blocked)
	}
	return out, nil
}

// refuseNonBuiltin answers 409 catalog_entry_not_approved for a package that
// is not compiled in, nil for a built-in one.
func refuseNonBuiltin(pkg string) error {
	if _, builtin := builtinCatalogEntries()[pkg]; !builtin {
		return lcErr(http.StatusConflict, "catalog_entry_not_approved", "Review and approve this package in the VM catalog before importing it")
	}
	return nil
}

// catalogGate is the import gate of design 7: a catalog in a fetching mode
// decides which packages may be imported. It resolves the current verified
// snapshot (its own read coalesces the refresh) and the stored decisions
// together, so an approval and a rejection cannot mix with an old document.
func (s *Service) catalogGate(ctx context.Context, pkg string) (catalogMark, bool, *catalogEntry, error) {
	// No reader (mode off) or no reference (off, placeholder floor): there is
	// no catalog and so no approval. Only a compiled-in package may import,
	// exactly as in v0.15.1; the artifact contract accepts any slug of a known
	// family, so this gate is what keeps a catalog-only package out.
	if s.Catalog == nil {
		return catalogMark{}, false, nil, refuseNonBuiltin(pkg)
	}
	if _, enabled := s.Catalog.store.policy.reference(); !enabled {
		return catalogMark{}, false, nil, refuseNonBuiltin(pkg)
	}
	sel, err := s.Catalog.read(ctx, false)
	if err != nil {
		return catalogMark{}, false, nil, err
	}
	// No verified catalog (unreachable with no last-good, off, refused): the
	// v0.15.1 path — only the compiled-in packages are importable. A
	// catalog-only package is refused like an unapproved one (nothing
	// non-built-in may be imported without a verified catalog and an
	// approval); a built-in package falls through to the legacy listing.
	if sel.document == nil || sel.store.db == nil {
		if _, builtin := builtinCatalogEntries()[pkg]; !builtin {
			return catalogMark{}, true, nil, lcErr(http.StatusConflict, "catalog_entry_not_approved", "Review and approve this package in the VM catalog before importing it")
		}
		return catalogMark{}, false, nil, nil
	}
	items, active, err := sel.store.inventory(ctx, PortalVersion)
	if err != nil {
		return catalogMark{}, false, nil, err
	}
	for _, item := range items {
		if item.entry.Package != pkg {
			continue
		}
		if item.state != stateBuiltin && item.state != stateApproved {
			return active, true, nil, lcErr(http.StatusConflict, "catalog_entry_not_approved",
				"Review and approve this package in the VM catalog before importing it")
		}
		e := item.entry
		if item.state == stateBuiltin {
			// The catalog may only add images to a built-in; the import keeps
			// the legacy listing path exactly as before.
			return active, true, nil, nil
		}
		return active, true, &e, nil
	}
	// Not in the verified catalog at all: only a compiled-in package may fall
	// back to the legacy listing (a package that exists nowhere is refused,
	// and an approved entry that left the catalog is gone, not importable).
	if _, builtin := builtinCatalogEntries()[pkg]; !builtin {
		return active, true, nil, lcErr(http.StatusConflict, "catalog_entry_not_approved",
			"Review and approve this package in the VM catalog before importing it")
	}
	return active, true, nil, nil
}

// CatalogStatus is the read-only catalog state for the admin page
// (GET /admin/template-updates/catalog). Without a reader the site is "off".
func (s *Service) CatalogStatus(ctx context.Context, force bool) (CatalogStatus, error) {
	if s.Catalog == nil {
		return CatalogStatus{Mode: string(catalogOff), Source: "builtin"}, nil
	}
	return s.Catalog.CatalogStatus(ctx, force)
}

func cloneVM(in []VMLine) []VMLine {
	b, _ := json.Marshal(in)
	var out []VMLine
	_ = json.Unmarshal(b, &out)
	for i := range out {
		if in[i].Latest != nil {
			out[i].Latest.Layers = in[i].Latest.Layers
			out[i].Latest.Info = in[i].Latest.Info
		}
	}
	return out
}

func cloneSB(in []SandboxRow) []SandboxRow {
	b, _ := json.Marshal(in)
	var out []SandboxRow
	_ = json.Unmarshal(b, &out)
	return out
}

// MergeInstalled fills Installed/Pinned and UpdateAvailable.
//
// A VM line is up to date on a provider when it holds a template whose pc-src- tag equals the
// latest digest prefix, or (pipeline-built native templates, which carry no digest) a pc-v-
// version ≥ the artifact's build (minute precision). "Update available" = the latest verified
// artifact is newer than everything installed on at least one reachable provider.
func MergeInstalled(d *Discovery, providers []ProviderView) {
	for i := range d.VM {
		row := &d.VM[i]
		row.Installed = []InstalledVM{}
		for _, p := range providers {
			if p.Templates == nil {
				continue
			}
			current := false
			for _, t := range p.Templates {
				inst, ok := installedFor(row, t)
				if !ok {
					continue
				}
				inst.ServiceID, inst.ServiceName = p.ID, p.Name
				row.Installed = append(row.Installed, inst)
				if row.Latest != nil && (inst.SourceDigest != "" && strings.HasPrefix(strings.TrimPrefix(row.Latest.Digest, "sha256:"), inst.SourceDigest) ||
					inst.SourceDigest == "" && inst.Version != "" && inst.Version >= row.Latest.Info.BuildVersion[:12]) {
					current = true
				}
			}
			if row.Latest != nil && !current {
				row.UpdateAvailable = true
			}
		}
		sort.Slice(row.Installed, func(a, b int) bool {
			if row.Installed[a].ServiceID != row.Installed[b].ServiceID {
				return row.Installed[a].ServiceID < row.Installed[b].ServiceID
			}
			return row.Installed[a].VMID < row.Installed[b].VMID
		})
	}
	for i := range d.Sandbox {
		row := &d.Sandbox[i]
		row.Pinned = []PinnedSandbox{}
		for _, p := range providers {
			names := make([]string, 0, len(p.SandboxImages))
			for n := range p.SandboxImages {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, tpl := range names {
				img := p.SandboxImages[tpl]
				name, dig, ok := SandboxNameOfImage(img)
				if !ok || name != row.Name {
					continue
				}
				row.Pinned = append(row.Pinned, PinnedSandbox{ServiceID: p.ID, ServiceName: p.Name, Template: tpl, Image: img, Digest: dig})
				if row.Latest != nil && dig != row.Latest.Digest {
					row.UpdateAvailable = true
				}
			}
		}
	}
}

// installedFor reports whether a cluster template row belongs to the VM line.
func installedFor(row *VMLine, t pve.ClusterResource) (InstalledVM, bool) {
	if t.Type != "qemu" || t.Template != 1 || t.Pool != pve.TemplatePool {
		return InstalledVM{}, false
	}
	tags := strings.Split(t.Tags, ";")
	has := func(want string) bool {
		for _, x := range tags {
			if x == want {
				return true
			}
		}
		return false
	}
	val := func(prefix string) string {
		for _, x := range tags {
			if strings.HasPrefix(x, prefix) {
				return strings.TrimPrefix(x, prefix)
			}
		}
		return ""
	}
	inst := InstalledVM{Node: t.Node, VMID: t.VMID, SourceDigest: val("pc-src-"), Published: has(pve.TagTemplatePub) || has(TagK8sPublished), Withdrawn: has(pve.TagTemplateWithdrawn)}
	if row.Variant == "kubernetes" {
		// Pipeline-built (images/k8s-node-template.sh): pc-k8s;pc-k8s-<ver dashes>;pc-k8s-os-<os>.
		// Imported by this feature: pc-tu-k8s;pc-k8sver-<ver dashes> (+ name pc-ghcr-<os>-…).
		ver := strings.ReplaceAll(row.KubernetesVersion, ".", "-")
		if has("pc-k8s") && has("pc-k8s-"+ver) && has("pc-k8s-os-"+row.OS) {
			return inst, true
		}
		if has("pc-tu-k8s") && val("pc-k8sver-") == ver && strings.HasPrefix(t.Name, "pc-ghcr-"+row.OS+"-") {
			inst.Version = strings.TrimPrefix(t.Name, "pc-ghcr-"+row.OS+"-k8s-"+ver+"-")
			return inst, true
		}
		return InstalledVM{}, false
	}
	if has(TagImport) && strings.HasPrefix(t.Name, "pc-ghcr-"+row.OS+"-os-") {
		// Imported by this feature (staged and withdrawn ones carry no pc-img-): the build is in the name.
		inst.Version = val(pve.TagTemplateVersion)
		if b := strings.TrimPrefix(t.Name, "pc-ghcr-"+row.OS+"-os-"); inst.Version == "" && len(b) >= 12 {
			inst.Version = b[:12]
		}
		return inst, true
	}
	if val(pve.TagTemplateImage) != row.OS {
		return InstalledVM{}, false
	}
	inst.Version = val(pve.TagTemplateVersion)
	return inst, true
}

// ── enqueue ────────────────────────────────────────────────────────────────────────────────────

// VMRequest is the admin's update request: a digest (confirmed in the dialog) and placement.
type VMRequest struct {
	Package       string `json:"package"`
	Digest        string `json:"digest"`
	ServiceID     string `json:"serviceId"`
	Node          string `json:"node"`
	ImportStorage string `json:"importStorage"`
	DiskStorage   string `json:"diskStorage"`
	// Publish is accepted for backward-compatible parsing only: false (or absent) is ignored and
	// true is refused with ErrPublishAtImport (HTTP 400). Imports always land staged; publishing
	// is a separate action after a passing smoke test.
	Publish bool `json:"publish"`
	// ConfirmDigest must repeat Digest: the dialog shows the exact digest and the admin confirms it.
	ConfirmDigest string `json:"confirmDigest"`
}

// PlacementOption is one node with its import-capable and template-capable storages.
type PlacementOption struct {
	Node           string   `json:"node"`
	ImportStorages []string `json:"importStorages"`
	DiskStorages   []string `json:"diskStorages"`
}

// PlacementOptions lists, per node, the active storages with import content and the active storages
// with images content (where a template disk can live), from pve.Client.DetectStorage. preferImport
// (the provider's configured importStorage) is listed first; nothing is guessed: the caller picks.
func PlacementOptions(caps map[string]pve.StorageCapability, preferImport string) []PlacementOption {
	byNode := map[string]*PlacementOption{}
	for name, c := range caps {
		for node, st := range c.Nodes {
			if !st.Active {
				continue
			}
			o := byNode[node]
			if o == nil {
				o = &PlacementOption{Node: node, ImportStorages: []string{}, DiskStorages: []string{}}
				byNode[node] = o
			}
			if c.HasContent("import") {
				o.ImportStorages = append(o.ImportStorages, name)
			}
			if c.HasContent("images") {
				o.DiskStorages = append(o.DiskStorages, name)
			}
		}
	}
	out := make([]PlacementOption, 0, len(byNode))
	for _, o := range byNode {
		sort.Slice(o.ImportStorages, func(i, j int) bool {
			if (o.ImportStorages[i] == preferImport) != (o.ImportStorages[j] == preferImport) {
				return o.ImportStorages[i] == preferImport
			}
			return o.ImportStorages[i] < o.ImportStorages[j]
		})
		sort.Strings(o.DiskStorages)
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	return out
}

// PlacementAllowed reports whether node offers both storages of an import (fail closed: an unknown
// node, or a storage not in its lists, is refused).
func PlacementAllowed(opts []PlacementOption, node, importStorage, diskStorage string) bool {
	for _, o := range opts {
		if o.Node == node {
			return contains(o.ImportStorages, importStorage) && contains(o.DiskStorages, diskStorage)
		}
	}
	return false
}

// ErrRefused marks what an import is refused for however often it is asked again: a request or an artifact that
// fails validation (errors.Is). A registry, network or database error does not carry it.
var ErrRefused = errors.New("refused")

// refusal is an ErrRefused with its own text.
type refusal string

func (r refusal) Error() string      { return string(r) }
func (refusal) Is(target error) bool { return target == ErrRefused }

// ErrDuplicate is an identical update already queued or running (or done) on that node.
var ErrDuplicate = errors.New("this artifact is already being imported (or was imported) on that node")

// EnqueueVM re-verifies the artifact by digest (never trusts a client-supplied tag/size), then
// commits the receipt and the durable job in one transaction.
func (s *Service) EnqueueVM(ctx context.Context, req VMRequest, actor string) (*Receipt, error) {
	if !s.VMEnabled {
		return nil, errors.New("VM template updates are not enabled on this site (PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED)")
	}
	if req.Publish {
		return nil, ErrPublishAtImport
	}
	if req.ConfirmDigest != req.Digest || !digestRE.MatchString(req.Digest) {
		return nil, refusal("confirm the exact digest to import")
	}
	if b, err := s.Receipts.Blocked(ctx, req.Digest); err != nil {
		return nil, err
	} else if b != nil {
		return nil, ErrBlocklisted
	}
	// The upstream withdrawal check first (design 7, D5): a digest the current
	// verified catalog lists in withdrawn is refused before any registry read.
	if err := s.withdrawalGate(ctx, req.Digest); err != nil {
		return nil, err
	}
	// The catalog gate next (design 7): a non-approved, non-built-in package
	// is refused before any registry read.
	_, _, entry, err := s.catalogGate(ctx, req.Package)
	if err != nil {
		return nil, err
	}
	var minimum *catalogEntry
	if entry != nil {
		found := false
		for _, img := range entry.Images {
			if img.Digest == req.Digest {
				found = true
			}
		}
		if !found {
			return nil, lcErr(http.StatusConflict, "catalog_image_missing",
				"This digest is not offered by the current catalog for this package; refresh the template list")
		}
		minimum = entry
	}
	reg, _, err := s.registry(ctx)
	if err != nil {
		return nil, err
	}
	versions, err := reg.ListVersions(ctx, req.Package)
	if err != nil {
		return nil, err
	}
	var cand *Candidate
	for _, cs := range NewestPerLine(req.Package, versions, 0) {
		for i := range cs {
			if cs[i].Digest == req.Digest {
				c := cs[i]
				cand = &c
			}
		}
	}
	if cand == nil {
		return nil, refusal("that digest is not a published version of the package with a contract tag")
	}
	v, err := VerifyVM(ctx, reg, *cand)
	if err != nil {
		return nil, fmt.Errorf("the artifact failed verification: %w", err)
	}
	p := VMPayload{Version: 1, Package: v.Package, Tag: v.Tag, Digest: v.Digest, DiskDigest: v.DiskDigest, DiskBytes: v.DiskBytes,
		VirtualSizeBytes: v.Manifest.Disk.VirtualSizeBytes, OS: v.Manifest.OS, Variant: v.Manifest.Variant, KubernetesVersion: v.Manifest.KubernetesVersion,
		BuildVersion: v.Manifest.BuildVersion, ServiceID: req.ServiceID, Node: req.Node, ImportStorage: req.ImportStorage, DiskStorage: req.DiskStorage}
	// An approved catalog entry's minimum resources reach the template (design
	// 7); a built-in import keeps the family default 2/2048.
	if minimum != nil {
		p.MinVCPU, p.MinMemoryMiB = minimum.MinVCPU, minimum.MinMemoryMiB
	}
	if err := p.Validate(); err != nil {
		return nil, refusal(err.Error())
	}
	raw, _ := json.Marshal(p)
	now := time.Now().UTC()
	rec := &Receipt{Kind: "vm", Payload: p, RequestedBy: actor, CreatedAt: now, UpdatedAt: now, Step: StepQueued}
	// Everything below runs in ONE transaction under an advisory lock on the payload identity, so
	// two concurrent enqueues of the same artifact/node cannot both pass the duplicate check.
	err = s.DB.WithTx(ctx, func(tc context.Context) error {
		if err := s.DB.LockXact(tc, "templateupdate-enqueue:"+p.Key()); err != nil {
			return err
		}
		prior, err := s.Receipts.ByKey(tc, p.ServiceID, p.Node, p.Digest)
		if err != nil {
			return err
		}
		for _, r := range prior {
			// A template verifiably deleted since (MarkTemplateGone) counts as a failed receipt.
			if r.TemplateGone {
				continue
			}
			// A template already made (the final write landed) blocks a re-import whatever its job
			// state: a job that died after its final write must not yield a duplicate template.
			if r.Step == StepTemplated || r.Step == StepSucceeded {
				return ErrDuplicate
			}
			// Otherwise a receipt is finished-failed when its step says failed OR its durable job is
			// dead (e.g. it died on a lease expiry before writing the failure). Everything else blocks.
			if r.Step == StepFailed {
				continue
			}
			if state, err := s.JobState(tc, r.ID); err == nil && state == "dead" {
				continue
			}
			return ErrDuplicate
		}
		// A failed earlier attempt keeps its own job row; a retry gets a distinct key.
		key := p.Key()
		if len(prior) > 0 {
			key = fmt.Sprintf("%s-%d", key, len(prior))
		}
		id, err := s.Jobs.EnqueueTx(tc, durablejobs.TemplateUpdateVM, key, raw, 3)
		if err != nil {
			return err
		}
		// Never overwrite an existing receipt (an identical key enqueued concurrently returns the
		// same job id): that would reset a running job's progress to "queued".
		if existing, err := s.Receipts.Load(tc, id); err != nil {
			return err
		} else if existing != nil {
			return ErrDuplicate
		}
		rec.ID = id
		return s.Receipts.Save(tc, rec)
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// ReplayableReceipt decides whether a dead template-update job may be replayed: only one whose
// receipt is still mid-flight (it died before finishing) resumes usefully. A failed or finished job
// is a no-op on replay; the retry path is a new import from the Template updates page.
func ReplayableReceipt(r *Receipt) error {
	switch {
	case r == nil:
		return errors.New("the template update receipt is missing")
	case r.Step == StepFailed:
		return errors.New("this template update failed; start a new import from Template updates instead of replaying")
	case r.Step == StepTemplated || r.Step == StepSucceeded:
		return errors.New("this template update already produced its template")
	case r.Cleaned:
		return errors.New("this template update's leftovers were already cleaned up; start a new import")
	}
	return nil
}

// JobState reads the durable job state of a receipt ("" when the row is gone, e.g. pruned).
func (s *Service) JobState(ctx context.Context, id string) (string, error) {
	if s.Jobs == nil {
		return "", nil
	}
	j, err := s.Jobs.Get(ctx, id)
	if err != nil {
		return "", nil
	}
	return j.State, nil
}

// JobTries reads how often the durable job of a receipt was started and the code its last failed try ended with (0
// and "" when the row is gone). The code is a fixed classification; the provider's text is in the API log.
func (s *Service) JobTries(ctx context.Context, id string) (attempts int, lastCode string) {
	if s.Jobs == nil {
		return 0, ""
	}
	j, err := s.Jobs.Get(ctx, id)
	if err != nil {
		return 0, ""
	}
	return j.Attempts, j.LastError
}

// History returns the newest receipts.
func (s *Service) History(ctx context.Context) ([]Receipt, error) { return s.Receipts.Recent(ctx, 50) }
