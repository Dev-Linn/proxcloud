package templateupdates

// catalog_withdrawal.go — upstream withdrawals (design 7, decision D5): a
// digest the current verified catalog lists in withdrawn is refused with
// 409 digest_withdrawn_upstream at import, smoke and publish. This is the
// publisher's list, distinct from the local blocklist (409 digest_withdrawn):
// a template already published from such a digest is never changed
// automatically — the catalog report (GET catalog, withdrawn) carries the
// reason and the advisory so the UI can show a banner with the existing
// Withdraw action. With the catalog off, pinned away or no verified catalog
// the gate is inert, exactly the v0.15.1 behaviour.

import (
	"context"
	"net/http"
)

func digestWithdrawnUpstreamError(w catalogWithdrawal) *LifecycleError {
	details := map[string]any{"reason": w.Reason, "since": w.Since}
	if w.Advisory != "" {
		details["advisory"] = w.Advisory
	}
	return &LifecycleError{Status: http.StatusConflict, Code: "digest_withdrawn_upstream",
		Message: "The publisher withdrew this digest upstream (" + w.Reason + "); choose another image",
		Details: details}
}

// currentDocument resolves the current verified catalog (its own read
// coalesces the refresh; a pin selects the pinned digest). A nil document
// means no verified catalog: the caller keeps the built-in behaviour.
func (s *Service) currentDocument(ctx context.Context) (*catalogDocument, error) {
	if s.Catalog == nil {
		return nil, nil
	}
	if _, enabled := s.Catalog.store.policy.reference(); !enabled {
		return nil, nil
	}
	sel, err := s.Catalog.read(ctx, false)
	if err != nil || sel.document == nil {
		return nil, err
	}
	return sel.document, nil
}

func docWithdrawn(doc *catalogDocument, digest string) (catalogWithdrawal, bool) {
	if doc == nil {
		return catalogWithdrawal{}, false
	}
	for _, w := range doc.Withdrawn {
		if w.Digest == digest {
			return w, true
		}
	}
	return catalogWithdrawal{}, false
}

// withdrawalGate refuses a digest the current verified catalog lists in
// withdrawn, before any registry read at import and before any provider
// change at smoke, Publish and Publish all.
func (s *Service) withdrawalGate(ctx context.Context, digest string) error {
	doc, err := s.currentDocument(ctx)
	if err != nil {
		return err
	}
	if w, ok := docWithdrawn(doc, digest); ok {
		return digestWithdrawnUpstreamError(w)
	}
	return nil
}

// UpstreamWithdrawn reports whether the current verified catalog lists the
// digest in withdrawn: the executors check it again when a queued, retried
// or replayed job starts, since the enqueue gate ran before the withdrawal.
func (s *Service) UpstreamWithdrawn(ctx context.Context, digest string) (bool, error) {
	doc, err := s.currentDocument(ctx)
	if err != nil {
		return false, err
	}
	_, ok := docWithdrawn(doc, digest)
	return ok, nil
}
