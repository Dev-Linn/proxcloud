package templateupdates

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

const (
	catalogRefreshInterval = 15 * time.Minute
	catalogRootInterval    = 24 * time.Hour
)

type catalogSource interface {
	fetch(context.Context, string) (catalogBytes, error)
}

// A nil document means to use the built-in list. An available last-good
// document still reports why the last attempt to refresh was unsuccessful.
type catalogSelection struct {
	document  *catalogDocument
	store     catalogStore
	source    string
	checkedAt time.Time
	failure   error
	// signing reports the verified signing time T the accepted document's
	// serial was bound to (design 6.3), for the panel's signed-time column.
	signing *catalogSigningTimes
}

// One reader per site/configuration. A successful fetch is not itself a
// cache of authority: cached reads pass through offline verification again.
type CatalogReader struct {
	store    catalogStore
	registry catalogSource
	// mirror is the validated PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY
	// ("" = the default ghcr.io); shown on the status as the fetch source.
	mirror string
	now    func() time.Time
	// audit receives one event per refresh refusal (design 6.3): downgrade,
	// equivocation, below-floor, re-run and every other refusal of a
	// candidate the reader itself read. A refused upload does NOT come
	// through it: catalogStore.upload audits its own refusals with the real
	// actor. Nil disables the audit trail.
	audit func(CatalogStatus)
	// refreshRoot is the trusted-root refresh the worker runs at start and
	// daily; nil uses the store verifier's. Tests inject a double.
	refreshRoot func(context.Context) error
	// rootFailed is set while a trusted-root refresh has failed since the
	// last successful one: the embedded snapshot is in use (design 6.2), and
	// a later key rotation may then make a new catalog unverifiable
	// (trusted_root_outdated). The status surfaces it to the operators.
	rootFailed   atomic.Bool
	mu           sync.Mutex
	checked      time.Time
	failure      error
	flight       singleflight.Group
	fetchTimeout time.Duration // zero uses the default
	// done is closed once Run's worker goroutine has returned, so a shutdown
	// can join it (cancel the context, then wait on Done) before touching the
	// reader's fields. A reader that never ran has no worker and is done.
	done chan struct{}
}

func (r *CatalogReader) read(ctx context.Context, force bool) (catalogSelection, error) {
	ref, enabled := r.store.policy.reference()
	if !enabled || r.store.policy.floor == catalogSerialFloorPlaceholder {
		return catalogSelection{source: "builtin"}, nil
	}
	if err := ctx.Err(); err != nil {
		return catalogSelection{}, err
	}
	// Coalesce network reads only. A forced request never joins a cached
	// lookup, while simultaneous forced requests share the same fetch.
	r.mu.Lock()
	checked, failure := r.checked, r.failure
	r.mu.Unlock()
	if !force && !checked.IsZero() && r.now().Before(checked.Add(cacheTTL)) {
		return r.fallback(ctx, checked, failure)
	}
	ch := r.flight.DoChan("refresh", func() (any, error) {
		// A caller can leave without canceling the other waiters. Don't
		// carry a request-scoped DB transaction into this shared operation.
		started := r.now().UTC()
		// If another flight completed after the initial read, use its
		// result instead of making a duplicate registry request.
		r.mu.Lock()
		latest, lastErr := r.checked, r.failure
		r.mu.Unlock()
		if latest.After(checked) && started.Before(latest.Add(cacheTTL)) {
			return catalogSelection{source: "last_good", checkedAt: latest, failure: lastErr}, nil
		}
		timeout := r.fetchTimeout
		if timeout <= 0 {
			timeout = time.Minute
		}
		fetchCtx, cancel := context.WithTimeout(context.Background(), timeout)
		raw, err := r.registry.fetch(fetchCtx, ref)
		cancel()
		var doc *catalogDocument
		var times *catalogSigningTimes
		if err == nil {
			acceptCtx, finish := context.WithTimeout(context.Background(), 10*time.Second)
			var got catalogSigningTimes
			doc, got, err = r.store.acceptWithTimes(acceptCtx, raw)
			if err == nil {
				times = &got
			}
			finish()
		}
		r.note(err)
		r.mu.Lock()
		r.checked, r.failure = started, err
		r.mu.Unlock()
		// A timed-out fetch must not cancel the last-good lookup. Each
		// remaining waiter uses its own live context for that read.
		return catalogSelection{document: doc, store: r.store, source: "registry", checkedAt: started, failure: err, signing: times}, nil
	})
	select {
	case <-ctx.Done():
		return catalogSelection{}, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return catalogSelection{}, result.Err
		}
		selection := result.Val.(catalogSelection)
		if selection.document == nil {
			return r.fallback(ctx, selection.checkedAt, selection.failure)
		}
		return selection, nil
	}
}

func (r *CatalogReader) fallback(ctx context.Context, checked time.Time, failure error) (catalogSelection, error) {
	doc, times, err := r.store.lastGood(ctx)
	if err == nil {
		return catalogSelection{document: doc, store: r.store, source: "last_good", checkedAt: checked, failure: failure, signing: times}, nil
	}
	if ctx.Err() != nil {
		return catalogSelection{}, ctx.Err()
	}
	// Logged even when the refresh failure is the one shown: this is why the
	// stored catalog is not served either.
	logRefusalCause(catalogRefusal(err), err)
	if failure == nil {
		failure = err
	}
	return catalogSelection{source: "builtin", checkedAt: checked, failure: failure}, nil
}

// CatalogStatus is the read-only state of the catalog for the admin page and
// GET /admin/template-updates/catalog: mode, source, serial, signed time,
// age, source commit and run, verification result, refusal reason and the
// entries (read-only; the approval flow of a later release decides import).
type CatalogStatus struct {
	Mode             string `json:"mode"`
	Source           string `json:"source"`
	Serial           string `json:"serial,omitempty"`
	SignedAt         string `json:"signedAt,omitempty"`
	AgeSeconds       int64  `json:"ageSeconds,omitempty"`
	GeneratedAt      string `json:"generatedAt,omitempty"`
	SourceCommit     string `json:"sourceCommit,omitempty"`
	RunRef           string `json:"runRef,omitempty"`
	Digest           string `json:"digest,omitempty"`
	Verification     string `json:"verification"`
	VerificationNote string `json:"verificationNote,omitempty"`
	Refusal          string `json:"refusal,omitempty"`
	// Alert names a refusal that is a tamper/rollback alarm rather than an
	// ordinary refresh failure ("catalog_equivocation", "catalog_downgrade"):
	// operators filter these apart from the ordinary refusals. It comes from
	// the last refresh or, while that raised none, from RefusedCandidate.
	Alert string `json:"alert,omitempty"`
	// RefusedCandidate is the catalog an upload or a serial reset was refused
	// for with such an alarm, until an upload, a reset or a newer catalog from
	// the registry is accepted.
	RefusedCandidate *CatalogRefusedCandidate `json:"refusedCandidate,omitempty"`
	// TrustedRoot reports that the daily trusted-root refresh has failed and
	// the embedded snapshot is in use (design 6.2): the catalog still verifies,
	// but a later key rotation may make new ones unverifiable.
	TrustedRoot string `json:"trustedRoot,omitempty"`
	// Recovery identifies the stored high-water mark for POST
	// catalog/serial/reset (design 6.3); in pinned mode it is not the shown
	// catalog. Nil when the site has no accepted mark yet.
	Recovery       *CatalogRecoveryMark `json:"recovery,omitempty"`
	CheckedAt      string               `json:"checkedAt,omitempty"`
	CatalogAgeDays float64              `json:"catalogAgeDays,omitempty"`
	// Registry is the host catalog fetches go to: a mirror
	// (PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY) when set, else ghcr.io.
	// Empty with no reader ("off") or on the release-placeholder floor.
	Registry string `json:"registry,omitempty"`
	// LastUpload names the actor and time of the most recent accepted
	// catalog upload (air-gapped sites, design 6.5): while it is set and
	// newer than the last automatic read, the source is "uploaded".
	LastUpload *CatalogUploadMark  `json:"lastUpload,omitempty"`
	Floor      string              `json:"floor"`
	Entries    []CatalogEntry      `json:"entries"`
	Withdrawn  []catalogWithdrawal `json:"withdrawn"`
}

// CatalogEntry is one line of the panel. State carries the decision
// (design 7): builtin/new/approved/changed/rejected/unsupported/gone.
type CatalogEntry struct {
	Package     string `json:"package"`
	DisplayName string `json:"displayName"`
	Family      string `json:"family"`
	Slug        string `json:"slug"`
	Variant     string `json:"variant"`
	Stability   string `json:"stability"`
	MinPortal   string `json:"minPortal"`
	Deprecated  bool   `json:"deprecated"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	TrustHash   string `json:"trustHash"`
	Newest      string `json:"newest,omitempty"`
	Images      int    `json:"images"`
	// Revision changes with every decision and names the decision this row
	// carries: an approve/reject/reset posts it back so two open dialogs
	// cannot silently overwrite one another ("" = no decision yet).
	Revision string `json:"revision,omitempty"`
	// ApprovedBy and ApprovedAt are the stored approval of an approved
	// entry (design 7: who, when, the serial and the trust hash).
	ApprovedBy string `json:"approvedBy,omitempty"`
	ApprovedAt string `json:"approvedAt,omitempty"`
}

// catalogAlert names a refusal that is a tamper/rollback alarm rather than an
// ordinary refresh failure, so the audit event lets operators filter
// catalog_equivocation (a published serial with another digest) and
// catalog_downgrade apart.
func catalogAlert(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errCatalogEquivocation):
		return "catalog_equivocation"
	case errors.Is(err, errCatalogDowngrade):
		return "catalog_downgrade"
	default:
		return ""
	}
}

// note records the outcome of one refresh attempt and audits refusals: one
// event with the refusal reason (downgrade, equivocation, below-floor,
// re-run, wrong identity, unreachable, ...).
func (r *CatalogReader) note(err error) {
	if err == nil {
		return
	}
	logRefusalCause(catalogRefusal(err), err)
	if r.audit == nil {
		return
	}
	r.audit(CatalogStatus{Refusal: catalogRefusal(err), Alert: catalogAlert(err)})
}

// CatalogStatus reports the current read-only state. force is the page's
// "Check now": it bypasses the 2-minute cache for the registry pointer.
func (r *CatalogReader) CatalogStatus(ctx context.Context, force bool) (CatalogStatus, error) {
	out := CatalogStatus{Mode: string(r.store.policy.mode), Floor: r.store.policy.floor}
	if r.store.policy.floor == catalogSerialFloorPlaceholder {
		out.Source, out.Verification, out.Refusal = "builtin", "not_set", "catalog_floor_not_set"
		return out, nil
	}
	sel, err := r.read(ctx, force)
	if err != nil {
		return out, err
	}
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	out.Source = sel.source
	if r.mirror != "" {
		out.Registry = r.mirror
	}
	// The recovery mark: the stored high-water mark the serial reset confirms
	// (design 6.3). Read even when the shown catalog failed to verify — the
	// mark may be exactly what needs resetting.
	if st, err := r.store.read(ctx); err == nil && st.Highest.Digest != "" {
		out.Recovery = &CatalogRecoveryMark{Serial: st.Highest.Serial, Digest: st.Highest.Digest}
		out.RefusedCandidate = st.RefusedCandidate
		if st.LastUpload != nil {
			out.LastUpload = &CatalogUploadMark{Actor: st.LastUpload.Actor, At: st.LastUpload.At}
			// The stored last-good came from an upload (or an uploaded serial
			// reset): report the source as "uploaded" while that is still
			// true. An accepted registry read clears the stored proof
			// (verifyAndCheck, and a fetched serial reset), so a later cached
			// or last-good read of a registry-accepted catalog can never be
			// mislabelled.
			if sel.document != nil {
				out.Source = "uploaded"
			}
		}
	}
	if !sel.checkedAt.IsZero() {
		out.CheckedAt = sel.checkedAt.UTC().Format(time.RFC3339)
	}
	if sel.failure != nil {
		out.Refusal = catalogRefusal(sel.failure)
		out.Alert = catalogAlert(sel.failure)
	}
	if out.Alert == "" && out.RefusedCandidate != nil {
		out.Alert = out.RefusedCandidate.Code
	}
	if r.rootFailed.Load() {
		out.TrustedRoot = "trusted_root_outdated"
	}
	if sel.document != nil {
		doc := sel.document
		out.Serial, out.GeneratedAt = doc.Serial, doc.GeneratedAt.UTC().Format(time.RFC3339)
		out.SourceCommit, out.RunRef = doc.Commit, doc.RunRef
		out.Withdrawn = doc.Withdrawn
		out.Verification = "verified"
		out.VerificationNote = "Signed by vm-catalog.yml on main"
		// The signed time T the serial was bound to, not the document's own
		// generated_at (the same job's clock, but unsigned).
		if sel.signing != nil && len(sel.signing.Verified) > 0 {
			earliest := sel.signing.Verified[0]
			for _, stamp := range sel.signing.Verified {
				if stamp.Before(earliest) {
					earliest = stamp
				}
			}
			out.SignedAt = earliest.UTC().Format(time.RFC3339)
		}
		if t, err := time.Parse(time.RFC3339, out.GeneratedAt); err == nil && now().After(t) {
			out.AgeSeconds = int64(now().Sub(t).Seconds())
			out.CatalogAgeDays = now().Sub(t).Hours() / 24
		}
		// The digest of the document shown, not the high-water mark: in pinned
		// mode a pin below the stored follow serial keeps the mark unchanged.
		out.Digest = doc.Digest
		items, _, err := r.store.inventory(ctx, PortalVersion)
		if err != nil {
			return out, err
		}
		for _, item := range items {
			plan := item.catalogLinePlan
			e := CatalogEntry{
				Package: plan.entry.Package, DisplayName: plan.entry.DisplayName, Family: plan.entry.Family,
				Slug: plan.entry.Slug, Variant: plan.entry.Variant, Stability: plan.entry.Stability,
				MinPortal: plan.entry.MinPortal, Deprecated: plan.entry.Deprecated != nil,
				State: plan.state, Reason: plan.reason, TrustHash: plan.entry.TrustHash,
				Images: len(plan.entry.Images), Revision: item.revision,
			}
			if item.decision != nil && item.decision.Status == stateApproved {
				e.ApprovedBy, e.ApprovedAt = item.decision.Actor, item.decision.At.UTC().Format(time.RFC3339)
			}
			if len(plan.entry.Images) > 0 {
				e.Newest = plan.entry.Images[0].Tag
			}
			out.Entries = append(out.Entries, e)
		}
	} else {
		out.Verification = sel.source
	}
	return out, nil
}

// CatalogConfig is what cmd/api builds the reader from. Mode "" is "follow";
// a mode "off" needs no database. Audit (may be nil) receives one event per
// refusal of a candidate; the event names the alarm refusals (equivocation,
// downgrade) through its Alert field. Registry is the optional catalog mirror
// host (PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY; validated by
// ValidateCatalogRegistryHost, "" = the default ghcr.io) and serves the
// catalog and bundle fetches only.
type CatalogConfig struct {
	Mode, Digest, Registry string
	DB                     *pgdoc.DB
	Audit                  func(st CatalogStatus)
}

// NewCatalogReader builds the reader, its store and the verifier. It returns
// (nil, nil) for mode "off": the caller keeps the v0.15.1 behaviour exactly.
// A fetching mode while the release floor is still its placeholder builds a
// reader that fetches nothing (behaves like off for fetching; the status
// reports refusal "catalog_floor_not_set") so the API boots on any build of
// the branch. A bad mode, pin or floor is a configuration error at start.
func NewCatalogReader(cfg CatalogConfig) (*CatalogReader, error) {
	r, err := newCatalogReader(cfg, catalogSerialFloor)
	if err != nil {
		return nil, err
	}
	if r != nil && r.store.policy.floor == catalogSerialFloorPlaceholder {
		slog.Warn("vm catalog fetching is off: the release floor is the placeholder; set the real catalog serial before release")
	}
	return r, nil
}

// newCatalogReader is NewCatalogReader with the floor injected: the floor is
// a per-test seam (the placeholder for the polarized fetches-nothing path, a
// real serial for the accept paths) so no test outcome depends on the
// compiled catalogSerialFloor, which the release prep replaces.
func newCatalogReader(cfg CatalogConfig, floor string) (*CatalogReader, error) {
	policy, err := newCatalogPolicy(cfg.Mode, cfg.Digest, floor)
	if err != nil {
		return nil, err
	}
	if policy.mode == catalogOff {
		return nil, nil
	}
	// A real configuration error (not a serial stamp) fails start; the
	// placeholder is not an error, it polarizes the reader below.
	if err = policy.checkFloorReady(); err != nil {
		return nil, err
	}
	// The release placeholder floor: the reader exists for its status (the
	// panel shows refusal "catalog_floor_not_set") but fetches nothing —
	// no registry or TUF request, and no DB state either (Ensure is a
	// no-op), because no catalog can ever pass the placeholder.
	polarized := floor == catalogSerialFloorPlaceholder
	var verifier catalogVerifier
	if !polarized {
		var sv *signedCatalogVerifier
		if sv, err = newCatalogVerifier(); err != nil {
			return nil, err
		}
		verifier = sv
	}
	// The catalog mirror host ("" = ghcr.io): a bad value is a start error,
	// like the mode, the pin or the floor.
	if err = ValidateCatalogRegistryHost(cfg.Registry); err != nil {
		return nil, err
	}
	r := &CatalogReader{
		store:    catalogStore{db: cfg.DB, policy: policy, verifier: verifier},
		registry: catalogRegistry{host: cfg.Registry},
		mirror:   cfg.Registry,
		// The clock: read() and run() call r.now() unguarded. Tests that need
		// a fixed clock set the field after construction.
		now:   time.Now,
		audit: cfg.Audit,
	}
	// A refused upload audits itself: catalogStore.upload writes its own
	// FAILURE operator event with the real actor and the candidate's
	// serial/digest when parsed (auditRefusal).
	return r, nil
}

// Ensure creates the catalog state table (like the other template-update
// stores). "off" and a reader polarized on the placeholder floor have
// nothing to create (no catalog can pass the placeholder).
func (r *CatalogReader) Ensure(ctx context.Context) error {
	if r == nil || r.store.policy.floor == catalogSerialFloorPlaceholder {
		return nil
	}
	return r.store.ensure(ctx)
}

// Run starts the online worker and returns at once: the worker is a
// goroutine that refreshes the embedded trusted root at start and daily (a
// failed refresh logs once and keeps the embedded root) and re-reads the
// catalog pointer at most every 15 minutes. Its startup root refresh alone can
// take 90 s, which must not hold up the caller (cmd/api boots on it). A nil
// reader ("off") does nothing. To stop the worker, cancel the context and
// wait on Done.
func (r *CatalogReader) Run(ctx context.Context) {
	if r == nil || r.store.policy.floor == catalogSerialFloorPlaceholder {
		return
	}
	r.done = make(chan struct{})
	refreshRoot := r.refreshRoot
	if refreshRoot == nil {
		refreshRoot = r.store.verifier.(*signedCatalogVerifier).refresh
	}
	go func() {
		defer close(r.done)
		r.run(ctx, refreshRoot, func(err error) { slog.Info("catalog refresh", "err", err) })
	}()
}

// Done is closed when Run's worker goroutine returns (or at once for a
// reader that never ran, which has no worker): cancel the context Run was
// given and wait on this to join the worker before touching the reader's
// fields.
func (r *CatalogReader) Done() <-chan struct{} {
	if r == nil || r.done == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return r.done
}

// run is the loop behind Run: the trusted-root refresh and the periodic
// catalog re-read. The caller owns the context and the worker's lifetime.
func (r *CatalogReader) run(ctx context.Context, refreshRoot func(context.Context) error, report func(error)) {
	if _, enabled := r.store.policy.reference(); !enabled {
		return
	}
	refresh := time.NewTicker(catalogRefreshInterval)
	roots := time.NewTicker(catalogRootInterval)
	defer refresh.Stop()
	defer roots.Stop()
	wasFailed := false
	updateRoot := func() {
		err := refreshRoot(ctx)
		r.rootFailed.Store(err != nil)
		if err != nil && !wasFailed && ctx.Err() == nil {
			report(catalogCode("catalog_trust_refresh_failed"))
		}
		wasFailed = err != nil
	}
	if ctx.Err() != nil {
		return
	}
	updateRoot()
	for {
		select {
		case <-ctx.Done():
			return
		case <-roots.C:
			updateRoot()
		case <-refresh.C:
			r.mu.Lock()
			next := r.checked.Add(catalogRefreshInterval)
			r.mu.Unlock()
			if r.now().Before(next) {
				continue
			}
			selection, err := r.read(ctx, false)
			if ctx.Err() != nil {
				return
			}
			if err != nil || selection.failure != nil {
				report(catalogCode("catalog_refresh_failed"))
			}
		}
	}
}
