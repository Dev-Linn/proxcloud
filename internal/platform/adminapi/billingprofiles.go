package adminapi

// billingprofiles.go serves /admin-api/v1/billing_profiles. activate/suspend/resume drive the
// ActivationService (KYC/promotional-credit/cloud suspend orchestration) — 501 when it is not
// wired, as with the /api/v1/admin billing-profile status transitions.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

type apiBPMember struct {
	Sub string `json:"sub,omitempty"`
}

type apiBillingProfile struct {
	ID             string        `json:"id,omitempty"`
	OrganizationID string        `json:"organization_id,omitempty"`
	Status         string        `json:"status,omitempty"`
	Members        []apiBPMember `json:"members"`
	FirstName      string        `json:"first_name,omitempty"`
	LastName       string        `json:"last_name,omitempty"`
	Email          string        `json:"email,omitempty"`
	Company        bool          `json:"company"`
	CompanyName    string        `json:"company_name,omitempty"`
	TaxNumber      string        `json:"tax_number,omitempty"`
	Address        string        `json:"address,omitempty"`
	City           string        `json:"city,omitempty"`
	ZipCode        string        `json:"zip_code,omitempty"`
	Region         string        `json:"region,omitempty"`
	Country        string        `json:"country,omitempty"`
	Phone          string        `json:"phone,omitempty"`
	Currency       string        `json:"currency,omitempty"`
	CreatedAt      *time.Time    `json:"created_at,omitempty"`
	UpdatedAt      *time.Time    `json:"updated_at,omitempty"`
}

// bpRequest is the billing-profile request body (snake_case).
type bpRequest struct {
	OrganizationID string        `json:"organization_id"`
	Members        []apiBPMember `json:"members"`
	FirstName      string        `json:"first_name"`
	LastName       string        `json:"last_name"`
	Email          string        `json:"email"`
	Company        bool          `json:"company"`
	CompanyName    string        `json:"company_name"`
	TaxNumber      string        `json:"tax_number"`
	Address        string        `json:"address"`
	City           string        `json:"city"`
	ZipCode        string        `json:"zip_code"`
	Region         string        `json:"region"`
	Country        string        `json:"country"`
	Phone          string        `json:"phone"`
	Currency       string        `json:"currency"`
}

func mapBP(bp *billing.BillingProfile) apiBillingProfile {
	return apiBillingProfile{
		ID: bp.ID, OrganizationID: bp.OrganizationID, Status: bp.Status,
		Members:   []apiBPMember{{Sub: bp.Sub}}, // single member: the profile's sub
		FirstName: bp.FirstName, LastName: bp.LastName, Email: bp.Email,
		Company: bp.Company, CompanyName: bp.CompanyName, TaxNumber: bp.VatCode,
		Address: bp.Address, City: bp.City, ZipCode: bp.ZipCode,
		Region: bp.County, Country: bp.Country, Phone: bp.Phone, Currency: bp.Currency,
		CreatedAt: bp.CreatedAt, UpdatedAt: bp.UpdatedAt,
	}
}

func (h *Handler) routeBillingProfiles(r chi.Router) {
	r.Get("/billing_profiles", h.bpsList)
	r.Post("/billing_profiles", h.bpCreate)
	r.Get("/billing_profiles/{id}", h.bpGet)
	r.Put("/billing_profiles/{id}", h.bpUpdate)
	r.Post("/billing_profiles/{id}/activate", h.bpActivate)
	r.Post("/billing_profiles/{id}/suspend", h.bpSuspend)
	r.Post("/billing_profiles/{id}/resume", h.bpResume)
}

func (h *Handler) bpsList(w http.ResponseWriter, r *http.Request) {
	req, ok := listParams(w, r)
	if !ok {
		return
	}
	f := pgdoc.M{}
	if v := r.URL.Query().Get("organization_id"); v != "" {
		f["organizationId"] = v
	}
	if v := r.URL.Query().Get("email"); v != "" {
		f["email"] = v
	}
	if v := r.URL.Query().Get("member_sub"); v != "" {
		f["sub"] = v
	}
	bps, err := findPage[billing.BillingProfile](r.Context(), h.db.C("billingProfile"), f, req)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	page, next := pageOut(req, bps, func(b billing.BillingProfile) string { return b.ID })
	out := make([]apiBillingProfile, 0, len(page))
	for i := range page {
		out = append(out, mapBP(&page[i]))
	}
	writeList(w, out, next)
}

func (h *Handler) bpGet(w http.ResponseWriter, r *http.Request) {
	var bp billing.BillingProfile
	if found, err := h.db.C("billingProfile").Get(r.Context(), chi.URLParam(r, "id"), &bp); err != nil || !found {
		apiNotFound(w)
		return
	}
	writeEntity(w, mapBP(&bp))
}

// bpSaveFailed answers a billing profile write that failed in the database.
const bpSaveFailed = "The billing profile could not be saved. Send the request again."

// mapBPRequest maps the request body: exactly ONE member whose sub must resolve.
func (h *Handler) mapBPRequest(w http.ResponseWriter, r *http.Request, req *bpRequest) (*billing.BillingProfile, bool) {
	if len(req.Members) != 1 {
		badRequest(w, "Only 1 billing profile member is supported.")
		return nil, false
	}
	u, err := h.users.FindBySub(r.Context(), req.Members[0].Sub)
	if err != nil {
		failed(w, err, bpSaveFailed)
		return nil, false
	}
	if u == nil {
		apiNotFoundMsg(w, "User not found")
		return nil, false
	}
	// The currency is folded to upper case and must be one the platform knows; blank stays blank (create takes the
	// base currency, update leaves the stored one).
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency != "" && !billing.CurrencyKnown(currency) {
		badRequest(w, "currency is not a known currency code")
		return nil, false
	}
	return &billing.BillingProfile{
		Sub: u.Sub, OrganizationID: req.OrganizationID,
		FirstName: req.FirstName, LastName: req.LastName, Email: req.Email,
		Company: req.Company, CompanyName: req.CompanyName, VatCode: req.TaxNumber,
		Address: req.Address, City: req.City, ZipCode: req.ZipCode,
		County: req.Region, Country: req.Country, Phone: req.Phone, Currency: currency,
		Contacts: []billing.Contact{{Email: req.Email, Name: req.FirstName + " " + req.LastName}},
	}, true
}

func (h *Handler) bpCreate(w http.ResponseWriter, r *http.Request) {
	var req bpRequest
	if !decodeBody(w, r, &req) {
		return
	}
	// An explicit organization_id must exist; without one, the create makes a "<first> <last>" organization below.
	var o *org.Organization
	if req.OrganizationID != "" {
		var err error
		o, err = h.orgs.FindByID(r.Context(), req.OrganizationID)
		if err != nil || o == nil {
			apiNotFoundMsg(w, "Organization not found")
			return
		}
	}
	// The members are checked before the organization is made: a refused create leaves nothing behind.
	bp, ok := h.mapBPRequest(w, r, &req)
	if !ok {
		return
	}
	if strings.TrimSpace(bp.Currency) == "" { // the base currency, as the profile an organization gets in the consoles ("" when unconfigured)
		bp.Currency, _ = billing.NewRepo(h.db).BaseCurrency(r.Context())
	}
	now := nowUTC()
	bp.ID, bp.Status, bp.CreatedAt, bp.UpdatedAt = newID(), billing.StatusNew, &now, &now
	newOrg := o == nil
	create := func(ctx context.Context) error {
		if newOrg {
			var err error
			if o, err = h.orgs.Insert(ctx, &org.Organization{Name: req.FirstName + " " + req.LastName, CustomInfo: map[string]any{}}); err != nil {
				return err
			}
		}
		bp.OrganizationID = o.ID
		if _, err := h.db.C("billingProfile").InsertOne(ctx, bp); err != nil {
			return err
		}
		o.BillingProfileID = bp.ID
		if err := h.saveOrganization(ctx, o, true); err != nil {
			_, _ = h.db.C("billingProfile").DeleteByID(ctx, bp.ID)
			return err
		}
		return nil
	}
	// A new organization has no projects, so its move asks no provider: the organization, the profile and the link go in
	// one transaction. An organization that existed may pay with another profile: its projects move to this one as on an
	// update, asked outside any transaction, and a refusal takes the new profile back out.
	var err error
	if newOrg {
		// Inside a transaction a statement on a missing table fails it (a table is made on first use only outside one), so
		// the tables the transaction reads and writes, the organization move's included, come first.
		for _, c := range []string{"organization", "billingProfile", "project", "billingConfiguration"} {
			if err := h.db.C(c).Ensure(r.Context()); err != nil {
				failed(w, err, bpSaveFailed)
				return
			}
		}
		err = h.db.WithTx(r.Context(), create)
	} else {
		err = create(r.Context())
	}
	if he := (*httpx.HTTPError)(nil); errors.As(err, &he) {
		saveOrganizationErr(w, err) // the move's refusals keep their status
		return
	}
	if err != nil {
		failed(w, err, bpSaveFailed)
		return
	}
	if newOrg {
		h.logAdmin(r, audit.ActionCreate, "ORGANIZATION", o.ID, o.Name)
	}
	h.logAdmin(r, audit.ActionCreate, "BILLING_PROFILE", bp.ID, bp.Email)
	writeEntity(w, mapBP(bp))
}

func (h *Handler) bpUpdate(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var existing billing.BillingProfile
	if found, err := h.db.C("billingProfile").Get(r.Context(), id, &existing); err != nil || !found {
		apiNotFound(w)
		return
	}
	var req bpRequest
	if !decodeBody(w, r, &req) {
		return
	}
	bp, ok := h.mapBPRequest(w, r, &req)
	if !ok {
		return
	}
	// The body replaces the contact and company fields as a set (one it leaves out is cleared); organization_id and
	// currency are written only when sent, and every other stored field stays as it is.
	set := pgdoc.M{"sub": bp.Sub, "company": bp.Company, "updatedAt": nowUTC()}
	var unset []string
	for k, v := range map[string]string{
		"firstName": bp.FirstName, "lastName": bp.LastName, "email": bp.Email, "companyName": bp.CompanyName,
		"vatCode": bp.VatCode, "address": bp.Address, "city": bp.City, "zipCode": bp.ZipCode, "county": bp.County,
		"country": bp.Country, "phone": bp.Phone,
	} {
		if v == "" {
			unset = append(unset, k)
		} else {
			set[k] = v
		}
	}
	if bp.OrganizationID != "" {
		set["organizationId"] = bp.OrganizationID
	}
	if bp.Currency != "" {
		set["currency"] = bp.Currency
	}
	profiles := h.db.C("billingProfile")
	if _, err := profiles.SetByID(r.Context(), existing.ID, set, unset); err != nil {
		badRequest(w, err.Error())
		return
	}
	var saved billing.BillingProfile
	if found, err := profiles.Get(r.Context(), existing.ID, &saved); err != nil || !found {
		apiNotFound(w)
		return
	}
	h.logAdmin(r, audit.ActionUpdate, "BILLING_PROFILE", saved.ID, saved.Email)
	writeEntity(w, mapBP(&saved))
}

// bpLoad resolves the profile for the activate/suspend/resume transitions (404 envelope).
func (h *Handler) bpLoad(w http.ResponseWriter, r *http.Request) (*billing.BillingProfile, bool) {
	var bp billing.BillingProfile
	if found, err := h.db.C("billingProfile").Get(r.Context(), chi.URLParam(r, "id"), &bp); err != nil || !found {
		apiNotFound(w)
		return nil, false
	}
	if h.activation == nil {
		seam(w, "billing-profile activation/suspension orchestration not implemented")
		return nil, false
	}
	return &bp, true
}

// bpActivate marks the activation constraint completed with source ADMIN_API (a non-NEW
// profile is a no-op — it has no effect for other statuses), then returns the profile.
func (h *Handler) bpActivate(w http.ResponseWriter, r *http.Request) {
	bp, ok := h.bpLoad(w, r)
	if !ok {
		return
	}
	if err := h.activation.Activate(r.Context(), bp, billing.SourceAdminAPI); err != nil {
		badRequest(w, err.Error())
		return
	}
	h.logAdmin(r, "ACTIVATE", "BILLING_PROFILE", bp.ID, bp.Email)
	writeEntity(w, mapBP(bp))
}

// bpSuspend suspends the profile with source API.
func (h *Handler) bpSuspend(w http.ResponseWriter, r *http.Request) {
	bp, ok := h.bpLoad(w, r)
	if !ok {
		return
	}
	if err := h.activation.Suspend(r.Context(), bp, "API"); err != nil {
		badRequest(w, err.Error())
		return
	}
	h.logAdmin(r, "SUSPEND", "BILLING_PROFILE", bp.ID, bp.Email)
	writeEntity(w, mapBP(bp))
}

// bpResume resumes the profile with source API.
func (h *Handler) bpResume(w http.ResponseWriter, r *http.Request) {
	bp, ok := h.bpLoad(w, r)
	if !ok {
		return
	}
	if err := h.activation.Unsuspend(r.Context(), bp, "API"); err != nil {
		badRequest(w, err.Error())
		return
	}
	h.logAdmin(r, "UNSUSPEND", "BILLING_PROFILE", bp.ID, bp.Email)
	writeEntity(w, mapBP(bp))
}
