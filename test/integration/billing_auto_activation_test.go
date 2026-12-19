//go:build integration

package integration

import (
	"context"
	"sync"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

func autoActivateInput() *billing.BillingProfile {
	return &billing.BillingProfile{
		Address: "1 Main St", City: "Austin", ZipCode: "78701", Country: "US",
		FirstName: "Ann", LastName: "Lee", Phone: "4155552671",
	}
}

// Two concurrent first-fill saves on the same NEW profile: only one claims NEW→ACTIVE, only
// one mints credits, and the loser must not revert the stored status to NEW (or a later save
// would claim and mint again).
func TestAutoActivationConcurrentFirstFill(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{
		"baseCurrency": "USD",
		"provisioningSettings": pgdoc.M{
			"promotionals": []any{pgdoc.M{"amount": 25, "daysValidity": 30}},
		},
	})
	repo := billing.NewRepo(db)

	// Timing-sensitive: repeat to give both saves a real chance to read NEW together.
	for i := 0; i < 15; i++ {
		bpID := pgdoc.NewID()
		mustInsert(t, db, "billingProfile", pgdoc.M{"_id": bpID, "status": "NEW", "email": "race@demo", "currency": "USD"})
		bp1, err := repo.FindByID(ctx, bpID)
		if err != nil || bp1 == nil {
			t.Fatalf("load bp1: %v", err)
		}
		bp2, err := repo.FindByID(ctx, bpID)
		if err != nil || bp2 == nil {
			t.Fatalf("load bp2: %v", err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for j, bp := range []*billing.BillingProfile{bp1, bp2} {
			wg.Add(1)
			go func(j int, bp *billing.BillingProfile) {
				defer wg.Done()
				<-start
				_, errs[j] = repo.PopulateBillingData(ctx, bp, autoActivateInput())
			}(j, bp)
		}
		close(start)
		wg.Wait()
		for j, err := range errs {
			if err != nil {
				t.Fatalf("iter %d save %d: %v", i, j, err)
			}
		}
		stored, err := repo.FindByIDReadOnly(ctx, bpID)
		if err != nil || stored == nil {
			t.Fatalf("reload stored: %v", err)
		}
		if stored.Status != billing.StatusActive || stored.ActivatedAt == nil {
			t.Fatalf("iter %d: profile reverted after concurrent first fill: status=%s activatedAt=%v", i, stored.Status, stored.ActivatedAt)
		}
		var credits []pricing.PromotionalCredit
		if err := db.C("promotionalCredit").Find(ctx, pgdoc.M{"billingProfileId": bpID}, &credits); err != nil {
			t.Fatal(err)
		}
		if len(credits) != 1 || credits[0].InitialAmount == nil || !credits[0].InitialAmount.Equal(decimal.NewFromInt(25)) {
			t.Fatalf("iter %d: want 1 x 25 sign-up credit, got %d: %+v", i, len(credits), credits)
		}
		// A later save also does not mint again.
		if _, err := repo.PopulateBillingData(ctx, stored, autoActivateInput()); err != nil {
			t.Fatalf("iter %d resave: %v", i, err)
		}
		n, _ := db.C("promotionalCredit").Count(ctx, pgdoc.M{"billingProfileId": bpID})
		if n != 1 {
			t.Fatalf("iter %d: resave minted a duplicate credit: %d", i, n)
		}
	}
}

// An affiliate-referred profile activated on the first-fill path receives the 10-credit
// sign-up bonus once, stamped in customInfo, and stays ACTIVE.
func TestAutoActivationAffiliateSignUpBonus(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	bpID := pgdoc.NewID()
	mustInsert(t, db, "billingProfile", pgdoc.M{
		"_id": bpID, "status": "NEW", "email": "aff@demo", "currency": "USD", "affiliateId": "aff-1",
	})
	repo := billing.NewRepo(db)
	bp, err := repo.FindByID(ctx, bpID)
	if err != nil || bp == nil {
		t.Fatalf("load bp: %v", err)
	}
	saved, err := repo.PopulateBillingData(ctx, bp, autoActivateInput())
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if saved.Status != billing.StatusActive || saved.ActivatedAt == nil {
		t.Fatalf("auto-activation not stamped: status=%s", saved.Status)
	}
	var credits []pricing.PromotionalCredit
	if err := db.C("promotionalCredit").Find(ctx, pgdoc.M{"billingProfileId": bpID}, &credits); err != nil {
		t.Fatal(err)
	}
	if len(credits) != 1 || credits[0].InitialAmount == nil || !credits[0].InitialAmount.Equal(decimal.NewFromInt(10)) {
		t.Fatalf("affiliate bonus: want 1 x 10, got %+v", credits)
	}
	stored, err := repo.FindByIDReadOnly(ctx, bpID)
	if err != nil || stored == nil {
		t.Fatalf("reload: %v", err)
	}
	if stored.Status != billing.StatusActive {
		t.Fatalf("status after bonus write: %s", stored.Status)
	}
	if _, ok := stored.CustomInfo["CFYAFF_BONUS_VALUE"]; !ok {
		t.Fatalf("bonus stamp missing in customInfo: %+v", stored.CustomInfo)
	}
	// A later save does not re-mint the bonus.
	if _, err := repo.PopulateBillingData(ctx, stored, autoActivateInput()); err != nil {
		t.Fatalf("resave: %v", err)
	}
	n, _ := db.C("promotionalCredit").Count(ctx, pgdoc.M{"billingProfileId": bpID})
	if n != 1 {
		t.Fatalf("resave minted a duplicate bonus: %d", n)
	}
}
