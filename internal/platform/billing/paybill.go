package billing

import (
	"context"
	"errors"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// PayService pays a SENT bill from the profile's
// credit balance (account + promotional credits), NO external gateway. Errors are sentinels
// the handler maps to 400 messages.
type PayService struct {
	repo     *Repo
	pricing  *pricing.Repo // tax rates for the account-credit gross legs (nil-safe → no tax)
	notifier Notifier
	reviewer ProfileReviewer
	billLink BillLinkFunc // {{billUrl}} in the bill_is_paid mail (nil → "")
}

// ProfileReviewer re-evaluates a profile's suspension after its balance changes.
// *SuspensionJob implements it.
//
// EXTRACTION SEAM: unlike the other three hooks this one does NOT become a network call — both
// sides (PayService and SuspensionJob) move into the billing service together, so it stays an
// in-process call. That is why it can keep taking a *BillingProfile rather than an id.
type ProfileReviewer interface {
	ReviewBillingProfile(ctx context.Context, profile *BillingProfile) error
}

func NewPayService(repo *Repo, pricingRepo *pricing.Repo) *PayService {
	return &PayService{repo: repo, pricing: pricingRepo}
}

// SetNotifier wires the email hook (bill-paid notification). Nil → no-op.
func (s *PayService) SetNotifier(n Notifier) { s.notifier = n }

// SetReviewer wires the suspension auto-resume hook (called after a bill flips PAID). Nil → no-op.
func (s *PayService) SetReviewer(r ProfileReviewer) { s.reviewer = r }

// SetBillLink wires the console deep-link resolver for {{billUrl}}. Nil → empty link.
func (s *PayService) SetBillLink(fn BillLinkFunc) { s.billLink = fn }

// Sentinel errors (the canonical messages).
var (
	ErrBillNotFound      = errors.New("Bill not found")
	ErrBillAlreadyPaid   = errors.New("Bill is already paid")
	ErrCannotPayOpenBill = errors.New("Cannot pay an open bill")
	ErrNotEnoughCredit   = errors.New("Not enough credit")
	ErrBillNotIssued     = errors.New("bill is not issued yet")
	ErrInvalidAmount     = errors.New("amount must be positive")
)

// PayBillWithCredits pays a bill from the credit balance:
// the bill must be SENT (PAID → already-paid, OPEN → cannot-pay-open); the credit balance must
// cover the FULL unpaid amount (no partial); settle promos-first-then-account-credits, persist
// the consumed credits + bill, and flip → PAID when nothing is left unpaid. The mail + the
// suspension review (side-effects) are out of scope for this slice (see TODO).
func (s *PayService) PayBillWithCredits(ctx context.Context, profile *BillingProfile, billID string, now time.Time) (*pricing.Bill, error) {
	// Read before the lock's transaction: a failed read would abort it, and the base currency tolerates failure.
	baseCurrency, _ := s.repo.BaseCurrency(ctx)
	taxes, err := LoadTaxTable(ctx, s.pricing)
	if err != nil {
		return nil, err
	}
	var bill *pricing.Bill
	paid := false
	err = s.repo.WithProfileLock(ctx, profile.ID, func(ctx context.Context) error {
		var err error
		bill, err = s.repo.BillByID(ctx, billID)
		if err != nil {
			return err
		}
		if bill == nil {
			return ErrBillNotFound
		}
		// Owner guard (mirrors the by-id lookup's owner check): a bill of another profile
		// must be invisible on the pay path, else a member of profile A could settle profile B's bill.
		if !billBelongsToProfile(bill, profile.ID) {
			return ErrBillNotFound
		}
		switch bill.Status {
		case pricing.BillStatusPaid:
			return ErrBillAlreadyPaid
		case pricing.BillStatusOpen:
			return ErrCannotPayOpenBill
		}

		x := pricing.NewExchanger(nil) // same-currency identity; live FX deferred

		promoCredits, err := s.repo.PromotionalCreditCandidates(ctx, profile.ID, now)
		if err != nil {
			return err
		}
		accountCredits, err := s.repo.AccountCreditsByProfile(ctx, profile.ID)
		if err != nil {
			return err
		}

		// unpaid amount converted into the product currency.
		unpaid, err := x.ExchangeToProductCurrency(pricing.GetUnpaidAmountBillProductCurrency(bill), bill.InvoiceCurrency, baseCurrency, now)
		if err != nil {
			return err
		}
		if creditBalance(promoCredits, accountCredits).Cmp(unpaid) < 0 {
			return ErrNotEnoughCredit
		}

		rates := taxes.ForBill(profile, bill, now)
		appliedPromo, acctSettlements, err := pricing.SettleBillAmount(bill, unpaid, promoCredits, accountCredits, rates, baseCurrency, profile.Currency, x, now)
		if err != nil {
			return err
		}

		// persist the consumed credits (their balances were mutated in place by the settlement)
		touched := map[string]bool{}
		for _, ap := range appliedPromo {
			touched[ap.PromotionalCreditID] = true
		}
		for _, pc := range promoCredits {
			if touched[pc.ID] {
				if err := s.repo.SavePromotionalCredit(ctx, pc); err != nil {
					return err
				}
			}
		}
		for _, as := range acctSettlements {
			if as.AccountCredit != nil {
				if err := s.repo.SaveAccountCredit(ctx, as.AccountCredit); err != nil {
					return err
				}
			}
		}

		if pricing.GetUnpaidAmountBillProductCurrency(bill).Cmp(decimal.Zero) <= 0 {
			bill.Status = pricing.BillStatusPaid
			paid = true
		}
		return s.repo.SaveBillDoc(ctx, bill)
	})
	if err != nil {
		return nil, err
	}
	if paid {
		s.afterBillPaid(ctx, profile, bill)
	}
	return bill, nil
}

// afterBillPaid runs the side-effects of a bill flipping PAID: the bill_is_paid mail with the
// invoice PDF and the suspension re-review → auto-resume a SUSPENDED profile once its balance
// clears. Both best-effort (a failure must not fail the pay).
func (s *PayService) afterBillPaid(ctx context.Context, profile *BillingProfile, bill *pricing.Bill) {
	NotifyBillPaid(ctx, s.notifier, s.repo, s.pricing, s.billLink, profile, bill)
	if s.reviewer != nil {
		_ = s.reviewer.ReviewBillingProfile(ctx, profile)
	}
}

// ManualPayment is an offline payment an operator confirms against a SENT bill (a bank
// transfer that showed up on the statement, cash, …). Amount is the GROSS amount received in
// the bill's invoice (profile) currency — what the bank statement shows; nil → the bill's
// full unpaid gross amount. PaidAt zero → now.
type ManualPayment struct {
	Amount     *decimal.Decimal
	Method     string // BANK_TRANSFER | OTHER
	Reference  string // free text (bank reference, receipt number)
	PaidAt     time.Time
	RecordedBy string // operator sub / key id (audit trail on the transaction metadata)
}

// RecordManualPayment records an offline payment on a SENT bill: a SUCCESS CollectTransaction
// (paymentGatewayId = the BankTransfer integration when one is configured) is applied to the bill
// through the golden settle helper so CollectedAmounts is recorded; when nothing is left unpaid
// the bill flips PAID with the same mail + suspension review as PayBillWithCredits. A partial
// amount leaves the bill SENT with the collected amount on it.
//
// The received gross maps back to the net product-currency amount the bill tracks proportionally:
// net = unpaidNet × received ÷ unpaidGross, exact for the full-payment default. A payment above
// that settles the bill and the rest becomes credit (splitReceived). unpaidGross is the amount the
// bill page and the mail ask for, and the received amount is taken at the currency's own decimals
// (whole yen). A rest that rounds to 0 there is closed by a payment without an amount, recorded as
// 0 received.
// ponytail: proportional gross→net; per-rate reverse tax if mixed-rate bills ever need cent-exact partials.
func (s *PayService) RecordManualPayment(ctx context.Context, billID string, p ManualPayment) (*pricing.Bill, *pricing.CollectTransaction, error) {
	// This read only finds the lock to take. The decision is made on the bill read under it.
	found, err := s.repo.BillByID(ctx, billID)
	if err != nil {
		return nil, nil, err
	}
	if found == nil {
		return nil, nil, ErrBillNotFound
	}
	now := time.Now().UTC()
	if p.PaidAt.IsZero() {
		p.PaidAt = now
	}
	// Read before the lock's transaction: a failed read would abort it, and the base currency tolerates failure.
	baseCurrency, _ := s.repo.BaseCurrency(ctx)
	profile, err := s.repo.FindByID(ctx, found.BillingProfileID)
	if err != nil {
		return nil, nil, err
	}
	if profile == nil { // orphan bill: still settle it, in the base currency
		profile = &BillingProfile{ID: found.BillingProfileID, Currency: baseCurrency}
	}
	if profile.Currency == "" {
		profile.Currency = baseCurrency
	}
	taxes, err := LoadTaxTable(ctx, s.pricing)
	if err != nil {
		return nil, nil, err
	}
	rate, err := pricing.NewExchanger(nil).GetExchangeRate(baseCurrency, profile.Currency, now)
	if err != nil {
		return nil, nil, err
	}
	gatewayID, err := s.repo.BankTransferGatewayID(ctx)
	if err != nil {
		return nil, nil, err
	}

	var bill *pricing.Bill
	var txn *pricing.CollectTransaction
	err = s.repo.WithProfileLock(ctx, found.BillingProfileID, func(ctx context.Context) error {
		var err error
		if bill, err = s.repo.BillByID(ctx, billID); err != nil {
			return err
		}
		if bill == nil {
			return ErrBillNotFound
		}
		switch bill.Status {
		case pricing.BillStatusPaid:
			return ErrBillAlreadyPaid
		case pricing.BillStatusOpen:
			return ErrBillNotIssued
		}
		unpaidNet := pricing.GetUnpaidAmountBillProductCurrency(bill)
		rates := taxes.ForBill(profile, bill, now)
		due := unpaidGross(bill, rates, rate, profile.Currency)

		// No amount: the whole unpaid net, also when it is so small that due rounds to 0.
		received, netBase, excessBase := due, unpaidNet, decimal.Zero
		if p.Amount != nil {
			received = p.Amount.Round(pricing.MinorUnitExponent(profile.Currency))
			if !received.IsPositive() {
				return ErrInvalidAmount
			}
			netBase, excessBase = splitReceived(received, due, rate.Mul(pricing.CalculateGrossAmount(unpaidNet, rates)), unpaidNet)
		} else if !unpaidNet.IsPositive() {
			return ErrInvalidAmount
		}
		amount := rate.Mul(netBase) // net in the profile currency (ApplyPaidCollectOnBill converts it back)

		paidAt := p.PaidAt.UTC()
		txn = &pricing.CollectTransaction{
			BillID:           bill.ID,
			BillingProfileID: bill.BillingProfileID,
			Currency:         profile.Currency,
			Amount:           &amount,
			GrossAmount:      &received,
			ExchangeRate:     &rate,
			PaymentGatewayID: gatewayID,
			Status:           pricing.CollectTransactionStatusSuccess,
			Metadata: map[string]any{
				"manual": true, "method": p.Method, "reference": p.Reference,
				"paidAt": paidAt.Format(time.RFC3339), "recordedBy": p.RecordedBy,
			},
			CreatedAt: &paidAt,
		}
		if excessBase.IsPositive() {
			txn.Metadata["overpaymentCredited"] = excessBase.String()
		}
		if txn, err = s.repo.SaveCollectTransaction(ctx, txn); err != nil {
			return err
		}
		if excessBase.IsPositive() {
			credit := &pricing.AccountCredit{
				BillingProfileID: bill.BillingProfileID, InitialAmount: &excessBase, Amount: &excessBase,
				Currency: baseCurrency, InvoiceCurrency: profile.Currency, InvoiceExchangeRate: &rate, CreatedAt: &now,
			}
			if err := s.repo.CreateAccountCreditForTxn(ctx, txn.ID, credit); err != nil {
				return err
			}
		}
		pricing.ApplyPaidCollectOnBill(bill, txn, baseCurrency)
		return s.repo.SaveBillDoc(ctx, bill)
	})
	if err != nil {
		return nil, nil, err
	}
	if bill.Status == pricing.BillStatusPaid {
		s.afterBillPaid(ctx, profile, bill)
	}
	return bill, txn, nil
}

// splitReceived splits a received gross amount into the net the bill takes and the net above what it owes, which
// becomes spendable credit. Up to due, the amount the bill shows, the share is taken of due, so paying due closes the
// bill. Above it the share is taken of gross, the amount before due was rounded to whole units: a share of due would
// multiply that rounding by the size of the payment. A credit has 2 decimals, so a third one received above due is not
// credited.
func splitReceived(received, due, gross, unpaidNet decimal.Decimal) (net, excess decimal.Decimal) {
	of := due
	if received.GreaterThan(due) {
		received, of = received.Truncate(2), gross
	}
	net = received
	if of.IsPositive() {
		net = unpaidNet.Mul(received).Div(of).Round(2)
	}
	if net.GreaterThan(unpaidNet) {
		return unpaidNet, net.Sub(unpaidNet)
	}
	return net, decimal.Zero
}

// billBelongsToProfile is the pay-path owner guard (mirrors the by-id lookup): a bill of another
// profile is invisible → ErrBillNotFound, so a member of one profile can't settle another's bill.
func billBelongsToProfile(bill *pricing.Bill, profileID string) bool {
	return bill != nil && bill.BillingProfileID == profileID
}

// creditBalance sums credit + promotional credit: Σ remaining
// promotional credit + Σ account-credit balance (base currency; the multi-currency
// account-credit conversion is a refinement — exact for the same-currency case).
func creditBalance(promo []*pricing.PromotionalCredit, account []*pricing.AccountCredit) decimal.Decimal {
	total := decimal.Zero
	for _, pc := range promo {
		if pc.RemainingAmount != nil {
			total = total.Add(*pc.RemainingAmount)
		}
	}
	for _, ac := range account {
		if ac.Amount != nil {
			total = total.Add(*ac.Amount)
		}
	}
	return total
}
