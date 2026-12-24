package billing

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// sendbill.go handles sendBill + the monthlyBill cron (sendBills): finalize
// every OPEN bill of a profile whose cycle has ended — delete-if-zero, skip SKIP profiles, else scale up, settle
// against the credit balance, and flip OPEN→PAID (fully covered) or OPEN→SENT (+dueAt 7 days). This is
// the linchpin the charge cron's OPEN bills depend on: without it they never become SENT, so
// monthlyCollect (collects SENT) and dunning (DueBills = SENT) have nothing to act on.
//
// NOTE: the savings-contract bill adjustment applied in sendBill (savingsContractAdjustmentsService
// .addBillAdjustments) is the separate Theme-B charge-adjustment item, not yet wired here.
type BillSendService struct {
	repo          *Repo
	pricing       *pricing.Repo // tax rates for the settle legs (nil-safe → no tax)
	notifier      Notifier
	billLink      BillLinkFunc                                                      // {{billUrl}} in the bill mails (nil → "")
	autoCollect   AutoCollector                                                     // charge the card right after the bill is issued (chargesAtIssue; nil → cron only)
	chargeBacklog func(context.Context, string, time.Time, time.Time) (bool, error) // PRIMARY, caller holds profile money lock
}

// AutoCollector charges a profile's SENT bills on its current card — wired from cmd/api
// to payment.CollectService.CollectBillingProfile (the same code the monthlyCollect cron runs, so
// a failure is e-mailed and retried the same way). Best-effort: the bill is already issued; the bill
// mail waits for the charge's outcome.
type AutoCollector func(ctx context.Context, profile *BillingProfile) error

// SetChargeBacklog defers invoice issuance until known durable work for the
// original cycle (including unresolved dead letters) is reconciled. DB-only.
func (s *BillSendService) SetChargeBacklog(fn func(context.Context, string, time.Time, time.Time) (bool, error)) {
	s.chargeBacklog = fn
}

// SetAutoCollector wires the pay-as-you-go charge hook. Nil → bills wait for the collect cron.
func (s *BillSendService) SetAutoCollector(fn AutoCollector) { s.autoCollect = fn }

func NewBillSendService(repo *Repo, pricingRepo *pricing.Repo) *BillSendService {
	return &BillSendService{repo: repo, pricing: pricingRepo}
}

// SetNotifier wires the bill-generated/paid email hook. Nil → no-op.
func (s *BillSendService) SetNotifier(n Notifier) { s.notifier = n }

// SetBillLink wires the console deep-link resolver for {{billUrl}}. Nil → empty link.
func (s *BillSendService) SetBillLink(fn BillLinkFunc) { s.billLink = fn }

// SendAllBills finalizes every profile's OPEN bills whose cycle has ended. Best-effort per profile (a
// single failure is logged and does not abort the run). Returns the number of bills finalized (SENT or PAID).
func (s *BillSendService) SendAllBills(ctx context.Context, now time.Time) (int, error) {
	profiles, err := s.repo.AllBillingProfiles(ctx)
	if err != nil {
		return 0, err
	}
	done := 0
	for i := range profiles {
		n, err := s.sendEndedBills(ctx, &profiles[i], now)
		if err != nil {
			slog.Error("bills not issued", "billingProfile", profiles[i].ID, "err", err)
		}
		done += n
	}
	return done, nil
}

// SendBillForProfile sends the profile's bills: finalize every OPEN bill of the profile whose cycle
// has ended, oldest first. Returns whether a bill was finalized.
func (s *BillSendService) SendBillForProfile(ctx context.Context, profile *BillingProfile, now time.Time) (bool, error) {
	n, err := s.sendEndedBills(ctx, profile, now)
	return n > 0, err
}

// sendEndedBills finalizes each OPEN bill of the profile whose cycle has ended, oldest first, and
// returns how many it finalized. Only the previous month's bill used to be looked at, so a bill not
// sent in the month after its cycle (charge work still queued or dead on every send of that month,
// the job off, a failed send) stayed OPEN for good: never invoiced, never collected. Each bill
// stands by itself: one that is still held back (sendBill) does not hold the others, and an error
// on one is returned after the rest were tried.
func (s *BillSendService) sendEndedBills(ctx context.Context, profile *BillingProfile, now time.Time) (int, error) {
	bills, err := s.endedOpenBills(ctx, profile.ID, now)
	if err != nil {
		return 0, err
	}
	done := 0
	var firstErr error
	for i := range bills {
		ok, err := s.sendBill(ctx, profile, bills[i].ID, now)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if ok {
			done++
		}
	}
	return done, firstErr
}

// sendBill finalizes one bill under the profile lock: delete it if empty, skip SKIP profiles, scale up,
// settle against credits, then flip OPEN→PAID (fully covered) or OPEN→SENT (+dueAt = sentAt + 7 days).
// The bill is read again inside the lock: a charge landing after the caller's read would otherwise be
// replaced by that older copy. So are the profile and the tax rates: the daily run reads the profiles at its
// start, and a tax setting or a country saved since then counts for this bill.
func (s *BillSendService) sendBill(ctx context.Context, profile *BillingProfile, billID string, now time.Time) (bool, error) {
	// Read before the lock's transaction: a failed read would abort it, and the base currency tolerates failure.
	baseCcy, _ := s.repo.BaseCurrency(ctx)
	x := pricing.NewExchanger(nil)
	// This read makes the table when there is none yet, which cannot be done inside the transaction.
	if _, err := LoadTaxTable(ctx, s.pricing); err != nil {
		return false, err
	}
	var rates []pricing.TaxRate
	key := "bill_is_paid"
	var bill *pricing.Bill
	sent, settled := false, false
	err := s.repo.WithProfileLock(ctx, profile.ID, func(ctx context.Context) error {
		var err error
		if bill, err = s.repo.BillByID(ctx, billID); err != nil || bill == nil || bill.Status != pricing.BillStatusOpen {
			return err
		}
		fresh, err := s.repo.FindByIDReadOnly(ctx, profile.ID)
		if err != nil {
			return err
		}
		if fresh != nil {
			if fresh.Currency == "" {
				fresh.Currency = profile.Currency // the caller's read filled it in (fillCurrency)
			}
			profile = fresh
		}
		// After the profile: a rule it is pinned to exists by then.
		taxes, err := LoadTaxTable(ctx, s.pricing)
		if err != nil {
			return err
		}
		if s.chargeBacklog != nil && bill.BillingCycle != nil && bill.BillingCycle.StartDate != nil && bill.BillingCycle.EndDate != nil {
			pending, err := s.chargeBacklog(ctx, profile.ID, *bill.BillingCycle.StartDate, *bill.BillingCycle.EndDate)
			if err != nil {
				return err
			}
			if pending {
				return nil
			}
		}
		// delete-if-zero: total amount 0 AND no positive item (an empty/zero accrual bill).
		positive := false
		for i := range bill.Items {
			if bill.Items[i].NetAmount.IsPositive() {
				positive = true
				break
			}
		}
		if bill.CalculateTotalAmount().IsZero() && !positive {
			return s.repo.DeleteBill(ctx, bill.ID)
		}
		if profile.Status == StatusSkip {
			return nil // SKIP profiles' invoices are not sent
		}
		if rates, err = taxes.ForProfile(profile, now); err != nil {
			return err
		}
		sent = true
		bill.InvoiceCurrency = profile.Currency
		bill.TaxRates = rates
		pricing.ScaleUpItems(bill)
		// Rounding the items can leave the discounts a fraction above them; the charge clamps the same
		// way on every pass. A bill is never issued below zero: that would be credit minted at send.
		pricing.ClampAdjustments(bill)

		grossTotal := pricing.GetUnpaidAmountBillProductCurrency(bill)
		if !grossTotal.IsPositive() {
			bill.Status = pricing.BillStatusPaid
			bill.SentAt, bill.DueAt = &now, nil // a bill set back to OPEN still has the due date of its earlier send
			if err := s.stampInvoiceNumber(ctx, bill, now); err != nil {
				return err
			}
			return s.repo.SaveBillDoc(ctx, bill)
		}

		// Settle the gross against the profile's credit balance (settleBillAmount); persist the
		// consumed credits, then decide PAID vs SENT on the remaining unpaid amount.
		settled = true
		// A promotional credit pays for a cycle it was valid in at any point: one that expired
		// between the start of the cycle and the send was dropped, though the usage it was granted
		// for was made while it stood. So the expiry is judged at the start of the bill's cycle.
		validAt := now
		if bill.BillingCycle != nil && bill.BillingCycle.StartDate != nil && bill.BillingCycle.StartDate.Before(now) {
			validAt = *bill.BillingCycle.StartDate
		}
		promoCredits, err := s.repo.PromotionalCreditCandidates(ctx, profile.ID, validAt)
		if err != nil {
			return err
		}
		accountCredits, err := s.repo.AccountCreditsByProfile(ctx, profile.ID)
		if err != nil {
			return err
		}
		appliedPromo, acctSettlements, err := pricing.SettleBillAmount(bill, grossTotal, promoCredits, accountCredits, rates, baseCcy, profile.Currency, x, now)
		if err != nil {
			return err
		}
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

		// The bill is issued now either way (sentAt = the invoice issue date); the number is stamped
		// before the mail so the template can print it.
		bill.SentAt = &now
		if err := s.stampInvoiceNumber(ctx, bill, now); err != nil {
			return err
		}
		if pricing.GetUnpaidAmountBillProductCurrency(bill).Cmp(decimal.Zero) <= 0 {
			bill.Status = pricing.BillStatusPaid
			bill.DueAt = nil
		} else {
			bill.Status = pricing.BillStatusSent
			due := now.AddDate(0, 0, 7) // sentAt + 7 days
			bill.DueAt = &due
			key = "bill_is_generated"
		}
		return s.repo.SaveBillDoc(ctx, bill)
	})
	if err != nil {
		return false, err
	}
	if !settled {
		return sent, nil
	}
	// The remainder is charged to the saved card BEFORE the mail (chargesAtIssue), so the customer
	// gets one mail for the outcome, never a bank-transfer request for a bill the card pays later.
	// The bill is persisted SENT first, so a gateway failure leaves a normal unpaid bill for the cron
	// + the customer. Settled → the collect already mailed bill_is_paid; outcome unknown (PENDING) →
	// the scanner mails it once known; declined / no card → bill_is_generated below.
	if bill.Status == pricing.BillStatusSent && s.autoCollect != nil && s.chargesAtIssue(ctx, profile, now) {
		_ = s.autoCollect(ctx, profile)
		if fresh, _ := s.repo.BillByID(ctx, bill.ID); fresh != nil {
			bill = fresh
		}
		if bill.Status == pricing.BillStatusPaid {
			return true, nil
		}
		// The bill was issued just now, so any PENDING charge on it is this one.
		if pending, _ := s.repo.PendingCollectForBill(ctx, bill.ID); len(pending) > 0 {
			return true, nil
		}
	}
	// Vars are built after the status/dueAt decision so the mail prints the due date, the unpaid
	// gross, the bank details and the console link the customer needs to pay without logging in.
	// The invoice PDF rides along (same document as the console download); a render failure only
	// drops the attachment — a notification must never break the billing state machine.
	notifyWith(ctx, s.notifier, key, profile, billMailVarsFull(ctx, s.repo, s.billLink, profile, bill, rates), invoiceAttachment(ctx, s.repo, s.pricing, profile, bill, now))
	return true, nil
}

// chargesAtIssue reports whether the freshly issued remainder is charged right away: always for a
// POSTPAID profile (no card → the collect's no-card mail); for a PREPAID one only with a usable saved
// card — the collect cron would charge that card a few hours later anyway.
func (s *BillSendService) chargesAtIssue(ctx context.Context, profile *BillingProfile, now time.Time) bool {
	if profile.IsPostpaid() {
		return true
	}
	card, _ := s.repo.CurrentCreditCard(ctx, profile.ID, profile.DefaultCardID, now)
	return card != nil
}

// stampInvoiceNumber assigns the sequential invoice number exactly once — on the transition out
// of OPEN. An already-numbered bill is never renumbered.
func (s *BillSendService) stampInvoiceNumber(ctx context.Context, bill *pricing.Bill, now time.Time) error {
	if bill.InvoiceNumber != "" {
		return nil
	}
	n, err := s.repo.NextInvoiceNumber(ctx, now)
	if err != nil {
		return err
	}
	bill.InvoiceNumber = n
	return nil
}

// endedOpenBills returns the profile's OPEN bills whose billing cycle has ended, oldest cycle first.
// The running month's bill is never one of them: issuing it would let the next charge open another
// that bills the month again. A cycle ends at its endDate, or a calendar month after its start when
// the bill carries none; a bill with no cycle at all cannot be placed and is left alone.
func (s *BillSendService) endedOpenBills(ctx context.Context, bpID string, now time.Time) ([]pricing.Bill, error) {
	bills, err := s.repo.BillsByBillingProfile(ctx, bpID)
	if err != nil {
		return nil, err
	}
	out := make([]pricing.Bill, 0, 1)
	for i := range bills {
		b := &bills[i]
		if b.Status != pricing.BillStatusOpen || b.BillingCycle == nil || b.BillingCycle.StartDate == nil {
			continue
		}
		end := b.BillingCycle.StartDate.UTC().AddDate(0, 1, 0)
		if b.BillingCycle.EndDate != nil {
			end = b.BillingCycle.EndDate.UTC()
		}
		if end.After(now) {
			continue
		}
		out = append(out, *b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].BillingCycle.StartDate.Before(*out[j].BillingCycle.StartDate)
	})
	return out, nil
}
