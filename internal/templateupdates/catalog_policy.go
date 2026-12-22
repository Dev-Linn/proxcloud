package templateupdates

import (
	"errors"
	"log/slog"
	"time"
)

// Catalog selection is separate from signature verification and import approval.
// A policy decision never replaces either check.
type catalogMode string

const (
	catalogFollow catalogMode = "follow"
	catalogPinned catalogMode = "pinned"
	catalogOff    catalogMode = "off"
)

// catalogCode is one fixed refusal code of the catalog (catalog_downgrade,
// catalog_invalid_size, ...). Every refusal is this type, bare or wrapped with
// %w, so the status, the audit and the HTTP mapping read the code itself and
// never compare message text. Two equal codes are the same error to errors.Is.
type catalogCode string

func (c catalogCode) Error() string { return string(c) }

// catalogCodeOf is the refusal code err carries, "" when it carries none (a
// driver or context error).
func catalogCodeOf(err error) catalogCode {
	var code catalogCode
	errors.As(err, &code)
	return code
}

// catalogRefusal is the code to show and to audit for err: its own, or
// catalog_check_failed, so no internal error text leaves the package.
func catalogRefusal(err error) string {
	if code := catalogCodeOf(err); code != "" {
		return string(code)
	}
	return "catalog_check_failed"
}

// logRefusalCause keeps what the shown code leaves out of err (a driver error,
// the parse detail of a document): the API log is the only place that has it.
func logRefusalCause(shown string, err error) {
	if err.Error() != shown {
		slog.Warn("vm catalog refused", "code", shown, "err", err)
	}
}

type catalogPolicy struct {
	mode  catalogMode
	pin   string
	floor string
}

// The floor must come from the compiled release, not the network, DB or operator.
// The production caller must supply the real floor once the first catalog is signed.
func newCatalogPolicy(mode, digest, floor string) (catalogPolicy, error) {
	if mode == "" {
		mode = string(catalogFollow)
	}
	p := catalogPolicy{mode: catalogMode(mode), pin: digest, floor: floor}
	// The release placeholder is exempt from the stamp check: newCatalogReader
	// turns a reader built on it into one that fetches nothing and reports
	// catalog_floor_not_set, and release_policy.py refuses a tag that still holds it.
	if _, ok := catalogStamp(floor); !ok && floor != catalogSerialFloorPlaceholder {
		return catalogPolicy{}, catalogCode("catalog_invalid_floor")
	}
	switch p.mode {
	case catalogPinned:
		if !digestRE.MatchString(digest) {
			return catalogPolicy{}, catalogCode("catalog_invalid_pin")
		}
	case catalogFollow, catalogOff:
		if digest != "" {
			return catalogPolicy{}, catalogCode("catalog_unexpected_pin")
		}
	default:
		return catalogPolicy{}, catalogCode("catalog_invalid_mode")
	}
	return p, nil
}

// checkFloorReady fails closed for a fetching mode with a floor that is
// neither a serial stamp nor the release placeholder (design 6.3). The
// placeholder is not a refusal (the stamp check exempts it, as in
// newCatalogPolicy): a fetching mode built while the floor is still the
// placeholder fetches nothing (newCatalogReader polarizes it: read() serves
// the built-in list, CatalogStatus reports refusal
// "catalog_floor_not_set", and the worker never runs) so the API boots on
// any build of the branch; the release gate (release_policy.py,
// TestCatalogSerialFloorPlaceholder) keeps refusing a tag until the
// placeholder is gone.
func (p catalogPolicy) checkFloorReady() error {
	if p.mode != catalogOff && p.floor != catalogSerialFloorPlaceholder {
		if _, ok := catalogStamp(p.floor); !ok {
			return catalogCode("catalog_invalid_floor")
		}
	}
	return nil
}

// Off (including the zero value) does not query the pointer or any registry.
func (p catalogPolicy) reference() (string, bool) {
	switch p.mode {
	case catalogFollow:
		return "v1", true
	case catalogPinned:
		return p.pin, true
	default:
		return "", false
	}
}

// Highest is a high-water mark, not necessarily the active catalog: a pin can
// select an older digest without weakening the next follow-mode refresh.
type catalogMark struct {
	Serial string
	Digest string
}

// These values must come from the verified certificate and timestamps, never
// the client clock, a raw bundle field or a timestamp in the document.
type catalogSigningTimes struct {
	NotBefore time.Time
	Verified  []time.Time
}

func (t catalogSigningTimes) check(generated time.Time) error {
	if t.NotBefore.IsZero() || len(t.Verified) == 0 {
		return catalogCode("catalog_missing_signing_time")
	}
	earliest := t.Verified[0]
	for _, stamp := range t.Verified {
		if stamp.IsZero() || stamp.Before(t.NotBefore) {
			return catalogCode("catalog_invalid_signing_time")
		}
		if stamp.Before(earliest) {
			earliest = stamp
		}
	}
	switch {
	case generated.Before(t.NotBefore.Add(-time.Hour)):
		return catalogCode("catalog_serial_stale")
	case generated.After(earliest.Add(5 * time.Minute)):
		return catalogCode("catalog_serial_future")
	}
	return nil
}

// nextMark is a pure decision for a verified candidate. Call it under the
// same transaction that reads the previous mark and writes the accepted
// bytes. Invalid state must never cause a silent reset.
func (p catalogPolicy) nextMark(highest, candidate catalogMark, times catalogSigningTimes) (catalogMark, error) {
	if p.mode != catalogFollow && p.mode != catalogPinned {
		return highest, catalogCode("catalog_disabled")
	}
	if _, ok := catalogStamp(p.floor); !ok {
		return highest, catalogCode("catalog_invalid_floor")
	}
	generated, ok := catalogStamp(candidate.Serial)
	if !ok || !digestRE.MatchString(candidate.Digest) {
		return highest, catalogCode("catalog_invalid_candidate")
	}
	if p.mode == catalogPinned && candidate.Digest != p.pin {
		return highest, catalogCode("catalog_pin_mismatch")
	}
	if candidate.Serial < p.floor {
		return highest, catalogCode("catalog_below_floor")
	}
	if err := times.check(generated); err != nil {
		return highest, err
	}
	// The only digest-less initial state is the compiled floor itself. An
	// older binary encountering a newer initial floor must fail closed: it
	// cannot distinguish that floor from an incomplete high-water mark.
	if highest == (catalogMark{Serial: p.floor}) {
		return candidate, nil
	}
	if _, ok := catalogStamp(highest.Serial); !ok || !digestRE.MatchString(highest.Digest) {
		return highest, catalogCode("catalog_invalid_high_water_mark")
	}
	switch {
	case candidate.Serial == highest.Serial && candidate.Digest != highest.Digest:
		return highest, errCatalogEquivocation
	case candidate.Serial < highest.Serial:
		if p.mode == catalogPinned {
			return highest, nil
		}
		return highest, errCatalogDowngrade
	default:
		return candidate, nil
	}
}

// The tamper/rollback alarms, distinct from the ordinary refresh failures:
// the reader's audit trail names them (see catalogAlert) so operators can
// filter them apart from an unreachable registry.
var (
	errCatalogEquivocation = catalogCode("catalog_equivocation")
	errCatalogDowngrade    = catalogCode("catalog_downgrade")
	// errCatalogRevokedLocally: this digest was retired by an audited serial
	// reset (design 6.3); it is refused from the pointer, a pin and a mirror.
	errCatalogRevokedLocally = catalogCode("catalog_revoked_locally")
)
