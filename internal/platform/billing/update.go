package billing

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Literal billing-details error messages (the
// default-locale values — trailing space preserved as in the resource bundle).
const (
	MsgFillToFieldBillingProfile = "You need to fill in all the fields for your billing profile. "
	MsgImpossibleChange          = "The change is not possible because there are unpaid invoices or credits in your account. "
)

// PopulateBillingData populates + validates the billing data:
// merge the request `input` onto the persisted `profile`, validating + normalizing
// (phone → E.164, currency resolved), then — on first fill of a NEW profile — run
// the auto-activation flow (NEW→ACTIVE + append activationConstraints + activatedAt)
// and persist. Returns the saved profile, or an *httpx.HTTPError (400) on invalid
// input / unparseable phone.
//
// Deferred (no effect on this response under the default seed):
//   - processConstraints bill/credit gates — no bills/credit exist until the rating
//     slice, so existsBill/existsAccountCredit are false (the impossibleChange guard
//     is present but unreachable for now).
//   - activation side-effects on OTHER aggregates (promo credit, project enable,
//     affiliate bonus, project bootstrap) — none mutate this profile's response.
func (r *Repo) PopulateBillingData(ctx context.Context, profile, input *BillingProfile) (*BillingProfile, error) {
	isFirstBillingFilling := strings.TrimSpace(profile.Address) == ""
	validInput := validateBillingDetails(input)

	if err := r.processConstraints(ctx, profile, input); err != nil {
		return nil, err
	}
	processBusinessBilling(profile, input)

	// contacts present in the body (even []) replace the profile's billing contacts; absent → kept.
	if input.Contacts != nil {
		contacts, err := NormalizeContacts(input.Contacts)
		if err != nil {
			return nil, err
		}
		profile.Contacts = contacts
	}

	if validInput {
		currency, _ := r.getCurrency(ctx, profile, input)
		profile.Currency = currency
		profile.Address = input.Address
		profile.City = input.City
		profile.County = input.County
		profile.Country = input.Country
		profile.FirstName = input.FirstName
		profile.LastName = input.LastName
		profile.Company = input.Company
		profile.CompanyName = input.CompanyName
		profile.VatCode = input.VatCode
		phone, err := e164MobileNumber(input.Phone, input.Country)
		if err != nil {
			return nil, err
		}
		profile.Phone = phone
		profile.ZipCode = input.ZipCode
	}

	if validInput && validateBillingDetails(profile) {
		activated := false
		if profile.Status == StatusNew && isFirstBillingFilling {
			var err error
			if activated, err = r.activateIfPossible(ctx, profile, SourceFillingBillingDetails); err != nil {
				return nil, err
			}
		}
		saved, err := r.saveDetails(ctx, profile, input.Contacts != nil, activated)
		if err != nil {
			return nil, err
		}
		if !activated {
			if saved.Status == StatusNew {
				if err := r.requestValidation(ctx, saved.ID); err != nil {
					return nil, err // the customer sees it and saves again: without the entry nobody would look at the profile
				}
			}
			return saved, nil
		}
		r.afterActivation(ctx, saved)
		return saved, nil
	}
	return nil, httpx.BadRequest(MsgFillToFieldBillingProfile)
}

// saveDetails writes the billing details of profile and returns the stored profile. Nothing else of the document is
// written: a card, a deposit, an operator or the suspension job may change the status at the same moment, and a save
// that put the status it read back would let the activation mint its credits again, or lift a suspension.
func (r *Repo) saveDetails(ctx context.Context, profile *BillingProfile, contacts, activated bool) (*BillingProfile, error) {
	set, unset := pgdoc.M{"company": profile.Company, "updatedAt": time.Now().UTC()}, []string{}
	for field, v := range map[string]string{
		"address": profile.Address, "city": profile.City, "county": profile.County, "country": profile.Country,
		"zipCode": profile.ZipCode, "firstName": profile.FirstName, "lastName": profile.LastName, "phone": profile.Phone,
		"companyName": profile.CompanyName, "vatCode": profile.VatCode,
	} {
		if v == "" {
			unset = append(unset, field)
		} else {
			set[field] = v
		}
	}
	if profile.Currency != "" {
		set["currency"] = profile.Currency
	}
	if contacts && len(profile.Contacts) == 0 {
		unset = append(unset, "contacts")
	} else if contacts {
		set["contacts"] = profile.Contacts
	}
	if activated {
		set["activationConstraints"] = profile.ActivationConstraints
	}
	if _, err := r.profiles.SetByID(ctx, profile.ID, set, unset); err != nil {
		return nil, err
	}
	saved, err := r.FindByIDReadOnly(ctx, profile.ID)
	if err == nil && saved == nil {
		err = httpx.NotFound("Billing profile not found")
	}
	return saved, err
}

// processBusinessBilling: for a company, copy the
// VAT code + company name. Redundant with the main copy block when the input is
// valid; kept for fidelity.
func processBusinessBilling(profile, input *BillingProfile) {
	if input.Company {
		profile.VatCode = input.VatCode
		profile.CompanyName = input.CompanyName
	}
}

// processConstraints blocks identity changes
// (country/company-flag/company-name/name) once sent bills or account credit exist.
// existsBill/existsAccountCredit are false until the rating slice → unreachable now.
func (r *Repo) processConstraints(_ context.Context, profile, input *BillingProfile) error {
	const existsBill, existsAccountCredit = false, false
	notBlank := func(s string) bool { return strings.TrimSpace(s) != "" }
	newCountry := notBlank(profile.Country) && profile.Country != input.Country
	newCompanyFlag := profile.Company != input.Company
	newCompanyName := notBlank(profile.CompanyName) && profile.CompanyName != input.CompanyName
	newName := !input.Company && notBlank(profile.LastName) && notBlank(profile.FirstName) &&
		(profile.LastName != input.LastName || profile.FirstName != input.FirstName)
	if (newCountry || newCompanyFlag || newCompanyName || newName) && (existsBill || existsAccountCredit) {
		return httpx.BadRequest(MsgImpossibleChange)
	}
	return nil
}

// getCurrency resolves the currency: the input currency if non-blank, else the profile's
// current currency (an admin-set non-base currency must survive a details save), else the
// configured base currency ("" when unconfigured).
func (r *Repo) getCurrency(ctx context.Context, profile, input *BillingProfile) (string, error) {
	if strings.TrimSpace(input.Currency) != "" {
		return input.Currency, nil
	}
	if profile != nil && strings.TrimSpace(profile.Currency) != "" {
		return profile.Currency, nil
	}
	return r.BaseCurrency(ctx)
}

// UpdateContacts replaces ONLY the profile's billing contacts (validated, de-duplicated) with a
// partial write — the tenant "invoice recipients" editor must not re-run the full billing-details
// validation nor rewrite the rest of the document.
func (r *Repo) UpdateContacts(ctx context.Context, profile *BillingProfile, contacts []Contact) (*BillingProfile, error) {
	normalized, err := NormalizeContacts(contacts)
	if err != nil {
		return nil, err
	}
	if normalized == nil {
		normalized = []Contact{}
	}
	now := time.Now().UTC()
	if _, err := r.profiles.SetByID(ctx, profile.ID, pgdoc.M{"contacts": normalized, "updatedAt": now}, nil); err != nil {
		return nil, err
	}
	profile.Contacts = normalized
	profile.UpdatedAt = &now
	return profile, nil
}

// activateIfPossible runs the activation flow for the
// profile-level mutations: when the auto-activation flow permits, append the passed
// constraint, flip NEW→ACTIVE, and stamp activatedAt. Reports whether it activated the profile
// (the caller then mints the sign-up credits, as ActivationService.Activate does). The
// NEW→ACTIVE write is conditional, so two that both read NEW only one activates.
func (r *Repo) activateIfPossible(ctx context.Context, profile *BillingProfile, source string) (bool, error) {
	if ok, err := r.mayActivate(ctx, profile, source); err != nil || !ok {
		return false, err
	}
	now := time.Now().UTC()
	won, err := r.claimActivation(ctx, profile.ID, now)
	if err != nil || !won {
		return false, err
	}
	if profile.ActivationConstraints == nil {
		profile.ActivationConstraints = []ActivationConstraintPassed{}
	}
	profile.ActivationConstraints = append(profile.ActivationConstraints, ActivationConstraintPassed{Source: source, PassedAt: &now})
	profile.Status = StatusActive
	profile.ActivatedAt = &now
	return true, nil
}

// afterActivation mints the credits every newly-activated profile receives: the affiliate
// sign-up bonus and the configured provisioning promotional credits. Shared by every path
// that activates a profile. Best-effort.
func (r *Repo) afterActivation(ctx context.Context, bp *BillingProfile) {
	r.signUpBonus(ctx, bp)
	r.provisionPromotionalCredits(ctx, bp)
}

// signUpBonus grants the affiliate sign-up bonus: an affiliate-referred profile gets a one-time
// 10-credit (60-day) promotional credit, stamped in customInfo so it never re-applies.
func (r *Repo) signUpBonus(ctx context.Context, bp *BillingProfile) {
	const bonusKey = "CFYAFF_BONUS_VALUE"
	if bp.AffiliateID == "" {
		return
	}
	if bp.CustomInfo != nil {
		if _, done := bp.CustomInfo[bonusKey]; done {
			return
		}
	}
	if err := r.createPromoCredit(ctx, bp.ID, decimal.NewFromInt(10), 60); err != nil {
		slog.Error("signUpBonus promo credit", "billingProfile", bp.ID, "err", err)
		return
	}
	if bp.CustomInfo == nil {
		bp.CustomInfo = map[string]any{}
	}
	bp.CustomInfo[bonusKey] = 10
	// Partial write: the bonus stamp must not full-replace the profile over a concurrent activation.
	_, _ = r.profiles.SetByID(ctx, bp.ID, pgdoc.M{"customInfo": bp.CustomInfo}, nil)
}

// provisionPromotionalCredits mints the provisioning promotional credits:
// billingConfiguration.provisioningSettings.promotionals[{amount,daysValidity}] each mint a
// promotional credit for the newly-activated profile. Best-effort.
func (r *Repo) provisionPromotionalCredits(ctx context.Context, bp *BillingProfile) {
	promos, err := r.ProvisioningPromotionals(ctx)
	if err != nil {
		slog.Error("provisioning promotionals read", "err", err)
		return
	}
	for _, p := range promos {
		if err := r.createPromoCredit(ctx, bp.ID, p.Amount, p.DaysValidity); err != nil {
			slog.Error("provisioning promotional credit", "billingProfile", bp.ID, "err", err)
		}
	}
}

// createPromoCredit creates a promotional credit (bpId, amount, daysValid, nil):
// daysValid must be >0 and amount >0 (a non-positive amount is silently skipped in saveCredit).
func (r *Repo) createPromoCredit(ctx context.Context, bpID string, amount decimal.Decimal, daysValid int) error {
	if daysValid <= 0 || !amount.IsPositive() {
		return nil
	}
	now := time.Now().UTC()
	exp := now.AddDate(0, 0, daysValid)
	_, err := r.InsertPromotionalCredit(ctx, &pricing.PromotionalCredit{
		BillingProfileID: bpID, InitialAmount: &amount, RemainingAmount: &amount,
		ExpirationDate: &exp, CreatedAt: &now, UpdatedAt: &now,
	})
	return err
}
