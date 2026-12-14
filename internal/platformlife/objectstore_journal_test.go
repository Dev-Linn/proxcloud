package platformlife

import (
	"bytes"
	"encoding/json"
	"testing"
)

// This is a stored response fixture, not a reconstruction from inventory.
func journalFixture(t *testing.T, f pendingFixture) *StoreClaimJournal {
	t.Helper()
	f.in.LastRunID = "pr-0123456789abcdef"
	return &StoreClaimJournal{
		InstallationID: f.in.ID, RunID: f.in.LastRunID, Operation: f.pair.Operation,
		ClassUID: f.pair.ClassUID, Storage: f.in.Spec.Storage.Boot,
		Tenant: StoreClaimReceipt{Namespace: "store-green", SizeGiB: 100, Sent: true,
			UID: f.pair.Tenant.UID, ResourceVersion: f.pair.Tenant.ResourceVersion},
		Internal: StoreClaimReceipt{Namespace: "store-blue", SizeGiB: 1024, Sent: true,
			UID: f.pair.Internal.UID, ResourceVersion: f.pair.Internal.ResourceVersion},
	}
}

func TestStoreClaimJournalRoundTrip(t *testing.T) {
	for _, bound := range []bool{false, true} {
		f := newBoundFixture(t)
		if !bound {
			f.pendingFixture = newPendingFixture(t)
		}
		old, err := json.Marshal(f.in)
		if err != nil || bytes.Contains(old, []byte(`"storeClaims"`)) {
			t.Fatal("unexpected journal on a legacy installation", err)
		}
		want := journalFixture(t, f.pendingFixture)
		f.in.Status.StoreClaims = want
		data, err := json.Marshal(f.in)
		if err != nil {
			t.Fatal(err)
		}
		var loaded Installation
		if err := json.Unmarshal(data, &loaded); err != nil || loaded.Status.StoreClaims == nil || *loaded.Status.StoreClaims != *want {
			t.Fatal("journal did not survive installation round trip", err)
		}
		f.in = &loaded
		if !loaded.ObjectStoreBlocked() || f.matches() == bound || f.bound() != bound {
			t.Fatalf("receipt comparison changed after round trip (bound=%t)", bound)
		}
		for _, id := range []string{"", "other", "pr-fedcba9876543210"} {
			loaded.Status.StoreClaims.RunID = id
			if f.matches() || f.bound() {
				t.Fatal("matched another or missing run")
			}
		}
		loaded.LastRunID, loaded.Status.StoreClaims.RunID = "bad", "bad"
		if f.matches() || f.bound() {
			t.Fatal("matched a malformed run")
		}
	}
}

func TestStoreClaimJournalPreservesPartial(t *testing.T) {
	f := newPendingFixture(t)
	st := &f.in.Status
	legacy := st.storeInventory()
	j := journalFixture(t, f)
	st.StoreClaims = j
	j.Internal.UID, j.Internal.ResourceVersion = "", ""
	saved := st.storeInventory()
	if legacy.matches(st) || !saved.matches(st) || f.matches() {
		t.Fatal("a send without an acknowledgement was lost or treated as confirmed")
	}
	j.Internal.UID = f.pair.Internal.UID
	if saved.matches(st) || f.matches() {
		t.Fatal("a partial edit overwrote the snapshot or supplied a missing version")
	}
	st.StoreClaims = nil
	if saved.matches(st) || !legacy.matches(st) {
		t.Fatal("dropping a partial journal must be distinguishable from preserving it")
	}
}

func TestStoreClaimContextUsesStoredValues(t *testing.T) {
	in := Installation{ID: "pi-12345678", ServiceID: "provider", LastRunID: "pr-0123456789abcdef"}
	in.Spec.Storage.Boot = "disk"
	if in.storeClaimContext() != (storeClaimContext{}) {
		t.Fatal("a legacy installation must not freeze these fields")
	}
	// None of the journal's fields can be trusted to name the owning context.
	in.Status.StoreClaims = &StoreClaimJournal{RunID: "stale", Storage: "other"}
	snapshot := in.storeClaimContext()
	if snapshot.installation != in.ID || snapshot.service != in.ServiceID || snapshot.run != in.LastRunID || snapshot.boot != in.Spec.Storage.Boot {
		t.Fatal("the journal substituted its own context for the installation's")
	}
	in.Name = "renamed"
	in.Status.Phase = PhaseFailed
	if snapshot != in.storeClaimContext() {
		t.Fatal("unrelated metadata and failure recording must remain writable")
	}
	in.LastRunID = in.Status.StoreClaims.RunID
	if snapshot == in.storeClaimContext() {
		t.Fatal("a stale journal cannot be made current by retargeting the installation")
	}
}

func TestStoreClaimJournalDrift(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*StoreClaimJournal)
	}{
		{"tenant UID", func(j *StoreClaimJournal) { j.Tenant.UID = j.Internal.UID }},
		{"internal UID", func(j *StoreClaimJournal) { j.Internal.UID = j.Tenant.UID }},
		{"tenant RV", func(j *StoreClaimJournal) { j.Tenant.ResourceVersion = "changed" }},
		{"internal RV", func(j *StoreClaimJournal) { j.Internal.ResourceVersion = "changed" }},
		{"tenant not sent", func(j *StoreClaimJournal) { j.Tenant.Sent = false }},
		{"internal not sent", func(j *StoreClaimJournal) { j.Internal.Sent = false }},
		{"tenant namespace", func(j *StoreClaimJournal) { j.Tenant.Namespace = "other" }},
		{"internal namespace", func(j *StoreClaimJournal) { j.Internal.Namespace = "other" }},
		{"tenant size", func(j *StoreClaimJournal) { j.Tenant.SizeGiB++ }},
		{"internal size", func(j *StoreClaimJournal) { j.Internal.SizeGiB++ }},
		{"installation id", func(j *StoreClaimJournal) { j.InstallationID = "pi-deadbeef" }},
		{"storage", func(j *StoreClaimJournal) { j.Storage = "other" }},
		{"operation", func(j *StoreClaimJournal) { j.Operation = j.ClassUID }},
		{"class UID", func(j *StoreClaimJournal) { j.ClassUID = j.Operation }},
	} {
		t.Run(tc.name+" bound", func(t *testing.T) {
			f := newBoundFixture(t)
			f.in.Status.StoreClaims = journalFixture(t, f.pendingFixture)
			tc.edit(f.in.Status.StoreClaims)
			if f.bound() {
				t.Fatal("journal drift accepted at binding")
			}
		})
		t.Run(tc.name+" pending", func(t *testing.T) {
			p := newPendingFixture(t)
			p.in.Status.StoreClaims = journalFixture(t, p)
			tc.edit(p.in.Status.StoreClaims)
			if p.matches() {
				t.Fatal("journal drift accepted while pending")
			}
		})
	}
}
