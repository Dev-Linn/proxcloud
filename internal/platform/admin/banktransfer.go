package admin

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// banktransfer.go serves the MUTATIONS of the bank-transfer surface (/api/v1/admin/bank-transfer):
// approve + reject. The two reads (GET list, GET /{id}) are ALREADY registered in handler.go
// (h.bankTransferList / h.bankTransferByID) and are intentionally NOT re-registered here.
//
// Call graph:
//
//	approve(id) = approveBankTransfer(id) THEN processAddFunds(accId)
//	reject(id)  = rejectBankTransfer(id, null) THEN processAddFunds(accId)
//
// approveBankTransfer = getBankTransfer(id)-or-404 → a pending deposit's amount above zero, else 400 → status=APPROVED
// → save.
// rejectBankTransfer  = getBankTransfer(id)-or-404 → status=REJECTED, comments=comments(null) → save.
//
// LIVE since dev230: after the persisted status flip, processAddFunds runs through
// h.refund.ProcessBankTransfer — for the manual BankTransfer gateway that is a pure datastore
// settlement (processAddFunds reads the transfer's status; no vendor call):
// APPROVED credits the account (txn SUCCESS + spendable credit + review/bill-settle side-effects),
// REJECTED marks the txn FAILED with the transfer's comments. h.refund == nil (tests) → 501.
// Response = the updated bankTransfer doc (single(bankTransfer)).
// (An audit UPDATE event is also written — the middleware emits it.)

const bankTransferCollection = "bankTransfer"

const bankTransferManagePerm = "admin:transaction:manage"

// routeBankTransfer registers ONLY the bank-transfer mutation routes. The {id} param name reuses
// the one handler.go already uses on /bank-transfer/{id} (chi requires a single param name at a
// given path position).
func (h *Handler) routeBankTransfer(r chi.Router) {
	r.Post("/bank-transfer/{id}/approve", h.bankTransferApprove)
	r.Post("/bank-transfer/{id}/reject", h.bankTransferReject)
	r.Get("/bank-transfer/{id}/proof", h.bankTransferProof)
}

// bankTransferProof streams the customer's proof-of-payment file (admin:transaction:read).
func (h *Handler) bankTransferProof(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:transaction:read") {
		return
	}
	id := chi.URLParam(r, "id")
	bt, err := h.repo.FindDoc(r.Context(), bankTransferCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	if bt == nil {
		httpx.WriteError(w, bankTransferNotFound(id))
		return
	}
	payment.WriteBankTransferProof(w, bt)
}

// bankTransferNotFound is the exact 404
// ("Bank transfer %s not found " — trailing space, interpolated).
func bankTransferNotFound(id string) *httpx.HTTPError {
	return httpx.NotFound(fmt.Sprintf("Bank transfer %s not found ", id))
}

// bankTransferApprove approves a transfer:
// getBankTransfer-or-404 → a pending deposit's amount above zero, else 400 → status=APPROVED → save →
// processAddFunds(accId).
func (h *Handler) bankTransferApprove(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, bankTransferManagePerm) {
		return
	}
	id := chi.URLParam(r, "id")
	existing, err := h.repo.FindDoc(r.Context(), bankTransferCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	if existing == nil {
		httpx.WriteError(w, bankTransferNotFound(id))
		return
	}
	// A pending deposit whose amount is not above zero (zero, below zero or missing) is refused before the transfer
	// leaves PENDING, so the operator can correct the amount and approve again.
	if h.billing != nil {
		txnID, _ := existing["accountCreditTransactionId"].(string)
		txn, err := h.billing.AccountCreditTransactionByID(r.Context(), txnID)
		if httpx.WriteError(w, err) {
			return
		}
		if txn != nil && txn.Status == "PENDING" && (txn.Amount == nil || !txn.Amount.Round(2).IsPositive()) {
			httpx.WriteError(w, payment.ErrCreditAmount)
			return
		}
	}
	// PENDING→APPROVED, once: a transfer already rejected or cancelled must not mint a credit.
	if !h.bankTransferResolve(w, r, id, pgdoc.M{"status": "APPROVED"}) {
		return
	}
	h.bankTransferSettle(w, r, id, "APPROVED")
}

// bankTransferResolve is the only way out of PENDING for an operator. A transfer already resolved
// is a 409 naming its state.
func (h *Handler) bankTransferResolve(w http.ResponseWriter, r *http.Request, id string, set pgdoc.M, unset ...string) bool {
	if h.billing == nil {
		httpx.WriteError(w, httpx.NewError(http.StatusNotImplemented, http.StatusNotImplemented, "billing repo not wired"))
		return false
	}
	won, err := h.billing.ResolveBankTransfer(r.Context(), id, set, unset...)
	if httpx.WriteError(w, err) {
		return false
	}
	if !won {
		cur, err := h.repo.FindDoc(r.Context(), bankTransferCollection, id)
		if httpx.WriteError(w, err) {
			return false
		}
		httpx.WriteError(w, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Bank transfer is already %v", cur["status"])))
		return false
	}
	return true
}

// bankTransferSettle runs the processAddFunds tail after an approve/reject flip and writes
// the response (the updated bankTransfer doc, single(bankTransfer)).
func (h *Handler) bankTransferSettle(w http.ResponseWriter, r *http.Request, id, status string) {
	if h.refund == nil {
		httpx.WriteError(w, httpx.NewError(http.StatusNotImplemented, http.StatusNotImplemented,
			"processAddFunds not implemented"))
		return
	}
	updated, err := h.repo.FindDoc(r.Context(), bankTransferCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	txnID, _ := updated["accountCreditTransactionId"].(string)
	comments, _ := updated["comments"].(string)
	if _, err := h.refund.ProcessBankTransfer(r.Context(), txnID, status, comments); httpx.WriteError(w, err) {
		return
	}
	// UPDATE BANK_TRANSFER audit — the middleware emits the admin event.
	httpx.OK(w, billing.BankTransferPublic(updated))
}

// bankTransferReject rejects a transfer (comments=null from the
// caller): getBankTransfer-or-404 → status=REJECTED, comments=null → save → processAddFunds.
func (h *Handler) bankTransferReject(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, bankTransferManagePerm) {
		return
	}
	id := chi.URLParam(r, "id")
	existing, err := h.repo.FindDoc(r.Context(), bankTransferCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	if existing == nil {
		httpx.WriteError(w, bankTransferNotFound(id))
		return
	}
	// status=REJECTED + comments CLEARED (the caller passes comments=null; an entity-save
	// DROPS null fields from the stored doc — $unset, not a stored null, else the raw read emits
	// "comments":null and breaks null-omission — live-caught on the dev230 drill).
	if !h.bankTransferResolve(w, r, id, pgdoc.M{"status": "REJECTED"}, "comments") {
		return
	}
	h.bankTransferSettle(w, r, id, "REJECTED")
}
