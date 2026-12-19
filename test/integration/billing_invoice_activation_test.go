//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// Saving a NEW profile's billing details activates it; the configured provisioning promotional
// credits are minted for that activation exactly as for an operator activation, and never twice.
func TestAutoActivationGrantsSignUpCredits(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{
		"baseCurrency": "USD",
		"provisioningSettings": pgdoc.M{
			"promotionals": []any{pgdoc.M{"amount": 25, "daysValidity": 30}},
		},
	})
	bpID := pgdoc.NewID()
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": bpID, "status": "NEW", "email": "new@demo", "currency": "USD"})
	repo := billing.NewRepo(db)
	bp, err := repo.FindByID(ctx, bpID)
	if err != nil || bp == nil {
		t.Fatalf("load bp: %v", err)
	}
	input := &billing.BillingProfile{
		Address: "1 Main St", City: "Austin", ZipCode: "78701", Country: "US",
		FirstName: "Ann", LastName: "Lee", Phone: "4155552671",
	}
	saved, err := repo.PopulateBillingData(ctx, bp, input)
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if saved.Status != billing.StatusActive || saved.ActivatedAt == nil ||
		len(saved.ActivationConstraints) != 1 || saved.ActivationConstraints[0].Source != billing.SourceFillingBillingDetails {
		t.Fatalf("auto-activation not stamped: status=%s %+v", saved.Status, saved.ActivationConstraints)
	}
	var credits []pricing.PromotionalCredit
	if err := db.C("promotionalCredit").Find(ctx, pgdoc.M{"billingProfileId": bpID}, &credits); err != nil {
		t.Fatal(err)
	}
	if len(credits) != 1 || credits[0].InitialAmount == nil || !credits[0].InitialAmount.Equal(decimal.NewFromInt(25)) {
		t.Fatalf("sign-up credits: want 1 x 25, got %+v", credits)
	}
	// A later details save does not mint again.
	if _, err := repo.PopulateBillingData(ctx, saved, input); err != nil {
		t.Fatalf("resave: %v", err)
	}
	n, _ := db.C("promotionalCredit").Count(ctx, pgdoc.M{"billingProfileId": bpID})
	if n != 1 {
		t.Fatalf("resave minted a duplicate credit: %d", n)
	}
}
