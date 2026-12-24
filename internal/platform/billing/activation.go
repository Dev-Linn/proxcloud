package billing

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// ConstraintType enumerates the activation constraint types.
const (
	ConstraintAlternative = "ALTERNATIVE"
	ConstraintDisabled    = "DISABLED"
	ConstraintRequired    = "REQUIRED"
)

// AutoActivationFlow is the auto-activation flow config
// subdocument (billingConfiguration.autoActivationFlow). When the whole subdoc is
// absent (the default seed), isAutoActivationConfigured is false (flow == nil),
// and filling billing details alone activates a NEW profile.
type AutoActivationFlow struct {
	// AutoActivationEnabled off keeps a card or a deposit from meeting the payment-method constraint, so an operator
	// activates those customers. It changes nothing else: with no constraint set, the billing details activate.
	AutoActivationEnabled    bool   `json:"autoActivationEnabled"`
	KYC                      string `json:"kyc,omitempty"`
	PaymentMethod            string `json:"paymentMethod,omitempty"`
	PaymentMethodCard        string `json:"paymentMethodCard,omitempty"`
	PaymentMethodDeposit     string `json:"paymentMethodDeposit,omitempty"`
	BillingProfileValidation string `json:"billingProfileValidation,omitempty"`
	// MinimumDepositAmount is read by minimumDeposit: kept raw, since the block is stored as it was sent and a value
	// that is no number must not fail the read of the others.
	MinimumDepositAmount json.RawMessage `json:"minimumDepositAmount,omitempty"`
}

func isDisabledCT(ct string) bool { return ct == ConstraintDisabled }

// isSetCT reports a constraint that counts: one never saved is blank and does not.
func isSetCT(ct string) bool { return ct == ConstraintRequired || ct == ConstraintAlternative }

// activatesOnPayment reports whether a card or a deposit counts for the activation.
func (f *AutoActivationFlow) activatesOnPayment() bool {
	return f.AutoActivationEnabled && isSetCT(f.PaymentMethod)
}

// minimumDeposit is the deposit the payment-method constraint asks for, in the base currency; zero when unset (any
// deposit will do). ok=false for a stored value that is no number: no deposit meets it.
func (f *AutoActivationFlow) minimumDeposit() (amount decimal.Decimal, ok bool) {
	raw := strings.Trim(string(f.MinimumDepositAmount), `"`)
	if raw == "" || raw == "null" {
		return decimal.Zero, true
	}
	amount, err := decimal.NewFromString(raw)
	return amount, err == nil
}

// activationFacts is what the stored documents say about a profile's constraints (Repo.activationFacts).
type activationFacts struct {
	validated bool            // an operator approved a validation of the profile
	card      bool            // it has a saved card that has not expired
	deposited decimal.Decimal // what it paid in and was not refunded, in the base currency
}

// activationFacts reads what the flow asks for; a constraint that does not count is not looked up.
func (r *Repo) activationFacts(ctx context.Context, bpID string, flow *AutoActivationFlow) (f activationFacts, err error) {
	if flow == nil {
		return f, nil
	}
	if isSetCT(flow.BillingProfileValidation) {
		if f.validated, err = r.profileValidations.Exists(ctx, pgdoc.M{"billingProfileId": bpID, "status": "APPROVED"}); err != nil {
			return f, err
		}
	}
	if !flow.activatesOnPayment() {
		return f, nil
	}
	card, err := r.CurrentCreditCard(ctx, bpID, "", time.Now().UTC())
	if err != nil {
		return f, err
	}
	f.card = card != nil
	credits, err := findTyped[pricing.AccountCredit](ctx, r.acctCredits, pgdoc.M{"billingProfileId": bpID})
	if err != nil {
		return f, err
	}
	for i := range credits {
		if credits[i].InitialAmount == nil || credits[i].RefundedAt != nil {
			continue
		}
		// The credit of a payment has the payment's id (CreateAccountCreditForTxn); one an operator granted has its own.
		paid, err := r.credits.Exists(ctx, pgdoc.M{"_id": credits[i].ID})
		if err == nil && !paid {
			paid, err = r.collects.Exists(ctx, pgdoc.M{"_id": credits[i].ID})
		}
		if err != nil {
			return f, err
		}
		if paid {
			f.deposited = f.deposited.Add(*credits[i].InitialAmount)
		}
	}
	return f, nil
}

// mayActivate reads what the constraints need and evaluates them for the source. For an operator nothing is read: a
// record that cannot be decoded must not stop the activation by hand.
func (r *Repo) mayActivate(ctx context.Context, bp *BillingProfile, source string) (bool, error) {
	if source == SourceAdmin || source == SourceAdminAPI {
		return true, nil
	}
	flow, err := r.autoActivationFlow(ctx)
	if err != nil {
		return false, err
	}
	facts, err := r.activationFacts(ctx, bp.ID, flow)
	if err != nil {
		return false, err
	}
	return canActivate(bp, flow, facts), nil
}

// ActivateOnPayment activates a NEW profile whose saved card (SourceCard) or deposit (SourceDeposit) was the last thing
// the payment-method constraint waited for. It acts only where that constraint is set and the billing details are
// filled in: elsewhere a payment has never activated anything. Best-effort, the payment itself stands.
func (r *Repo) ActivateOnPayment(ctx context.Context, bpID, source string) {
	ctx = context.WithoutCancel(ctx) // a customer closing the page must not stop it between the status and the credits
	if err := r.activateOnPayment(ctx, bpID, source); err != nil {
		slog.Error("activate on payment", "billingProfile", bpID, "source", source, "err", err)
	}
}

func (r *Repo) activateOnPayment(ctx context.Context, bpID, source string) error {
	flow, err := r.autoActivationFlow(ctx)
	if err != nil || flow == nil || !flow.activatesOnPayment() {
		return err
	}
	bp, err := r.FindByIDReadOnly(ctx, bpID)
	if err != nil || bp == nil || bp.Status != StatusNew || !validateBillingDetails(bp) {
		return err
	}
	activated, err := r.activateIfPossible(ctx, bp, source)
	if err != nil || !activated {
		return err
	}
	// The status is written already; a partial write leaves the rest of the document to whoever is editing it.
	if _, err := r.profiles.SetByID(ctx, bp.ID, pgdoc.M{"activationConstraints": bp.ActivationConstraints, "updatedAt": time.Now().UTC()}, nil); err != nil {
		slog.Error("activate on payment: record the constraint", "billingProfile", bp.ID, "err", err)
	}
	slog.Info("billing profile activated", "id", bp.ID, "source", source)
	r.afterActivation(ctx, bp)
	return nil
}

// requestValidation puts a NEW profile into the operator's validation queue when the validation constraint is set and
// it is not in the queue or approved already. A rejected customer who saves the details again gets a new entry.
func (r *Repo) requestValidation(ctx context.Context, bpID string) error {
	flow, err := r.autoActivationFlow(ctx)
	if err != nil || flow == nil || !isSetCT(flow.BillingProfileValidation) {
		return err
	}
	if err := r.profileValidations.Ensure(ctx); err != nil {
		return err
	}
	return r.WithProfileLock(ctx, bpID, func(ctx context.Context) error {
		open, err := r.profileValidations.Exists(ctx, pgdoc.M{"billingProfileId": bpID, "status": pgdoc.M{"$in": []string{"PENDING", "APPROVED"}}})
		if err != nil || open {
			return err
		}
		now := time.Now().UTC()
		_, err = r.profileValidations.InsertOne(ctx, pgdoc.M{"billingProfileId": bpID, "status": "PENDING", "createdAt": now, "updatedAt": now})
		return err
	})
}

type constraintResult struct {
	passed bool
	ctype  string
}

// canActivate evaluates every activation constraint, for a
// source that is no operator (mayActivate); all REQUIRED must pass,
// and if any ALTERNATIVE exists at least one must pass. flow == nil ⇒ only the
// filling-billing-details constraint is REQUIRED (and always passes), so a NEW
// profile activates under the default seed.
func canActivate(bp *BillingProfile, flow *AutoActivationFlow, facts activationFacts) bool {
	results := []constraintResult{
		fillingBillingDetailsConstraint(flow),
		billingProfileValidationConstraint(flow, facts),
		kycConstraint(bp, flow),
		paymentMethodConstraint(flow, facts),
	}
	return canActivateFromConstraints(results)
}

// canActivateFromConstraints applies the REQUIRED/ALTERNATIVE rule to the constraint results.
func canActivateFromConstraints(results []constraintResult) bool {
	for _, r := range results {
		if r.ctype == ConstraintRequired && !r.passed {
			return false
		}
	}
	hasAlt, altPassed := false, false
	for _, r := range results {
		if r.ctype == ConstraintAlternative {
			hasAlt = true
			if r.passed {
				altPassed = true
			}
		}
	}
	if hasAlt {
		return altPassed
	}
	return true
}

// fillingBillingDetailsConstraint is the filling-billing-details constraint:
// isPassed is always true; the type is REQUIRED unless auto-activation is
// configured with KYC/payment/validation enabled. There are no KYC integrations
// in this build, so the KYC clause of areAllDisabled is always satisfied.
func fillingBillingDetailsConstraint(flow *AutoActivationFlow) constraintResult {
	ctype := ConstraintRequired
	if flow != nil {
		// areAllDisabled: (kyc disabled || no KYC integrations) && payment disabled && validation disabled.
		// No KYC integrations are wired → the kyc clause holds.
		allDisabled := isDisabledCT(flow.PaymentMethod) && isDisabledCT(flow.BillingProfileValidation)
		if !allDisabled {
			ctype = ConstraintDisabled
		}
	}
	return constraintResult{passed: true, ctype: ctype}
}

// billingProfileValidationConstraint is the billing-profile-validation constraint:
// isPassed = an operator approved the profile's validation;
// type = DISABLED unless configured. Only consulted when configured (flow != nil).
func billingProfileValidationConstraint(flow *AutoActivationFlow, facts activationFacts) constraintResult {
	if flow == nil {
		return constraintResult{passed: false, ctype: ConstraintDisabled}
	}
	return constraintResult{passed: facts.validated, ctype: flow.BillingProfileValidation}
}

// kycConstraint is the know-your-customer constraint: when not configured,
// isPassed = true and type = DISABLED.
func kycConstraint(bp *BillingProfile, flow *AutoActivationFlow) constraintResult {
	if flow == nil {
		return constraintResult{passed: true, ctype: ConstraintDisabled}
	}
	passed := true
	if !isDisabledCT(flow.KYC) {
		passed = allVerificationsVerified(bp)
	}
	return constraintResult{passed: passed, ctype: flow.KYC}
}

// paymentMethodConstraint is the payment-method constraint: when not
// configured, isPassed = true and type = DISABLED. The card and deposit constraints say which
// method it takes, by the same REQUIRED/ALTERNATIVE rule; with neither set, any method will do.
// They have no effect of their own: with the payment method DISABLED nothing about payment is asked.
func paymentMethodConstraint(flow *AutoActivationFlow, facts activationFacts) constraintResult {
	if flow == nil {
		return constraintResult{passed: true, ctype: ConstraintDisabled}
	}
	minimum, ok := flow.minimumDeposit()
	deposit := ok && facts.deposited.IsPositive() && facts.deposited.GreaterThanOrEqual(minimum)
	passed := facts.card || deposit
	if isSetCT(flow.PaymentMethodCard) || isSetCT(flow.PaymentMethodDeposit) {
		passed = canActivateFromConstraints([]constraintResult{
			{passed: facts.card, ctype: flow.PaymentMethodCard},
			{passed: deposit, ctype: flow.PaymentMethodDeposit},
		})
	}
	return constraintResult{passed: passed, ctype: flow.PaymentMethod}
}

// allVerificationsVerified performs the KYC check: a nil/empty verifications list
// passes (all-match over an empty set is true). Verification objects aren't typed
// yet, so a non-empty list is treated as unverified until the KYC slice lands.
func allVerificationsVerified(bp *BillingProfile) bool {
	return len(bp.Verifications) == 0
}
