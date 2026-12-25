package project

// cloud_lb_certs.go — the TLS certificates of a project, which its load balancers' tls and https listeners present:
//
//	GET    /api/v1/project/{id}/certificates           list (what each certificate says, and where it is in service)
//	POST   /api/v1/project/{id}/certificates           upload {name, certificate, privateKey}: PEM chain and PEM key
//	GET    /api/v1/project/{id}/certificates/{certId}  one certificate
//	PUT    /api/v1/project/{id}/certificates/{certId}  new content {certificate, privateKey, acceptLostNames}
//	DELETE /api/v1/project/{id}/certificates/{certId}  409 while a listener names it
//
// A certificate has an id that never changes and content that does. A listener names the id, so new content needs no
// change of a listener: each balancer that names it gets a new file and a new config line in one checked push
// (pve/lbtls.go), and the certificate's places say where the new content was seen in service (lbCertPlaces). A row may
// also stand for a certificate that is still being issued: it has no content yet, a listener may name it all the same,
// and the first content reaches the balancer as any other.
//
// The chain and the key are stored as one blob sealed with the portal's encryption key (textcrypt.BlobKeys, AES-GCM),
// bound to the project and the certificate's id: a blob copied to another row does not open. Without a key of the
// portal nothing is stored and nothing is served: the upload answers 503. No route returns the key, and no log line
// or audit event holds it; the only place it is written to is the certificate directory of an appliance.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	// lbMaxProjectCerts is how many certificates a project holds.
	lbMaxProjectCerts = 50

	// The status of a certificate; a row without one is an upload in service. ISSUING and WAITING are of one that has
	// no content yet: it is being issued, or that waits for somebody to do something.
	lbCertActive  = "ACTIVE"
	lbCertIssuing = "ISSUING"
	lbCertWaiting = "WAITING"

	// What a place is to a certificate (lbCertPlace). CURRENT alone says that the content of now was seen in service on
	// every appliance; PARTIAL, that it was on some of them.
	lbPlaceWaiting  = "WAITING"
	lbPlaceUpdating = "UPDATING"
	lbPlaceCurrent  = "CURRENT"
	lbPlacePartial  = "PARTIAL"
	lbPlaceBehind   = "BEHIND"
	// lbPlaceUpdatingFor is how long a push may be under way before the place reads BEHIND: past the platform's own
	// retries (lbRetry).
	lbPlaceUpdatingFor = 5 * time.Minute

	// lbCertTryNow is what brings a certificate to a balancer after the platform's own retries, on every site: the services
	// sync runs only where the operator turned the scheduled jobs on. The console saves a balancer only when something was
	// changed, and a customer who no longer has the key file has that way alone.
	lbCertTryNow = "To try again now, choose Replace again with the same files, or save any change of the load balancer"

	lbCertNoKeyMsg = "TLS certificates are not available: the portal has no encryption key to protect them with. Ask the operator to set an encryption key of 32 characters or more"
)

// SetLBCertificates wires the lb_certificates collection and the key its blobs are sealed with (keys nil: no
// certificate is taken or served).
func (h *Handler) SetLBCertificates(s *pgdoc.Store, keys *textcrypt.BlobKeys) {
	h.lbCerts, h.lbCertKeys = s, keys
}

// lbCertificate is a row of lb_certificates. Sealed is never part of an answer (lbCertView).
type lbCertificate struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"projectId"`
	Name      string     `json:"name"`
	CreatedAt *time.Time `json:"createdAt"`
	CreatedBy string     `json:"createdBy,omitempty"`
	// Generation counts the contents the certificate has had (0: a row from before it, which had one), and UpdatedAt is
	// when the one of now came.
	Generation int        `json:"generation,omitempty"`
	UpdatedAt  *time.Time `json:"updatedAt,omitempty"`
	Status     string     `json:"status,omitempty"`
	pve.LBCertificate
	KeyID  string `json:"keyId"`  // the portal key the blob is sealed with (public)
	Sealed string `json:"sealed"` // base64 of the sealed chain and key
	// A certificate of a Kubernetes cluster's Service (cloud_lb_cluster_tls.go): ProjectID is the cluster's owner
	// name, not a project. SecretHash is the hash of the Secret it came from; Refused, when the check refused that
	// Secret, is why, and such a row holds no certificate.
	SecretHash string `json:"secretHash,omitempty"`
	Refused    string `json:"refused,omitempty"`
}

// waits: the certificate is still being issued and never had content.
func (c *lbCertificate) waits() bool {
	return c.Sealed == "" && (c.Status == lbCertIssuing || c.Status == lbCertWaiting)
}

// serves: there is a certificate, and a listener that names it presents it.
func (c *lbCertificate) serves() bool { return c != nil && !c.waits() }

// generation is what the API says of it: 1 for a certificate from before generations, 0 for one without content.
func (c *lbCertificate) generation() int {
	if c.waits() {
		return 0
	}
	return max(c.Generation, 1)
}

// lbCertView is a certificate as the API answers it: everything but the blob.
type lbCertView struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  *time.Time `json:"createdAt"`
	UpdatedAt  *time.Time `json:"updatedAt,omitempty"`
	Generation int        `json:"generation"`
	Status     string     `json:"status"`
	pve.LBCertificate
	// UsedBy are the load balancers with a listener that names the certificate, and Places what was seen of it there.
	UsedBy   []string      `json:"usedBy"`
	Places   []lbCertPlace `json:"places"`
	Warnings []string      `json:"warnings,omitempty"`
}

// lbCertPlace is one place a certificate is used in, a load balancer.
type lbCertPlace struct {
	Kind   string `json:"kind"` // load-balancer
	Ref    string `json:"ref"`  // the id of its cloud resource
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

func lbCertAAD(projectID, id string) []byte {
	return []byte("lb-certificate\x00" + projectID + "\x00" + id)
}

// lbCertOpen is the certificate's file for an appliance. It fails closed: without the key, or for a blob that is not
// this project's and this id's, there is no file.
func (h *Handler) lbCertOpen(c *lbCertificate) (pve.LBCertFile, error) {
	blob, err := base64.StdEncoding.DecodeString(c.Sealed)
	if err != nil {
		return pve.LBCertFile{}, textcrypt.ErrBlob
	}
	plain, err := h.lbCertKeys.Open(c.KeyID, blob, lbCertAAD(c.ProjectID, c.ID))
	if err != nil {
		return pve.LBCertFile{}, err
	}
	return pve.LBCertFile{Name: c.File, PEM: string(plain)}, nil
}

// lbCertsUsed maps a certificate id to the names of the project's balancers with a listener that names it.
func (h *Handler) lbCertsUsed(ctx context.Context, projectID string) (map[string][]string, error) {
	rows, err := h.cloud.FindByProjectAndType(ctx, projectID, cloud.TypeLoadBalancer)
	if err != nil {
		return nil, err
	}
	used := map[string][]string{}
	for _, lb := range lbsOfRows(rows) {
		for _, l := range lb.Listeners {
			for _, id := range l.Certificates {
				if !slices.Contains(used[id], lb.Name) {
					used[id] = append(used[id], lb.Name)
				}
			}
		}
	}
	return used, nil
}

// lbCertPlaces is every load balancer of a project's own that names a certificate, by certificate id, with what its row
// says of the certificate's content of now. The row holds what each appliance was seen to serve, by the hash of its
// config, and the config names a certificate by the digest of its whole chain. So the config is rendered with the files
// of now and compared, and the generations it was seen with as well: nothing is concluded from a push that was sent, nor
// from a read of before the content of now came.
func (h *Handler) lbCertPlaces(ctx context.Context, proj *Project, certs []lbCertificate) (map[string][]lbCertPlace, error) {
	rows, err := h.cloud.FindByProjectAndType(ctx, proj.ID, cloud.TypeLoadBalancer)
	if err != nil {
		return nil, err
	}
	byID := map[string]*lbCertificate{}
	for i := range certs {
		byID[certs[i].ID] = &certs[i]
	}
	out := map[string][]lbCertPlace{}
	for i := range rows {
		lb, err := lbOfRow(&rows[i])
		if err != nil || lb.Cluster != nil {
			continue
		}
		var named []string
		for j := range lb.Listeners {
			l := &lb.Listeners[j]
			l.CertFiles = nil
			for _, id := range l.Certificates {
				if c := byID[id]; c.serves() {
					l.CertFiles = append(l.CertFiles, c.File)
				}
				if !slices.Contains(named, id) {
					named = append(named, id)
				}
			}
		}
		gens := lbCertGens(lb, byID)
		for _, id := range named {
			c := byID[id]
			if c == nil {
				continue
			}
			p := lbCertPlace{Kind: "load-balancer", Ref: rows[i].ID, Name: lb.Name}
			if p.State, p.Reason = lbPlaceWaiting, ""; !c.waits() {
				since := lbLatest(c.CreatedAt, c.UpdatedAt, rows[i].UpdatedAt)
				p.State, p.Reason = lbCertStateOn(lb, gens, proj.Status == StatusEnabled, time.Since(since) < lbPlaceUpdatingFor)
			}
			out[id] = append(out[id], p)
		}
	}
	return out, nil
}

func lbLatest(times ...*time.Time) (last time.Time) {
	for _, t := range times {
		if t != nil && t.After(last) {
			last = *t
		}
	}
	return last
}

// lbCertGens is the generation of each certificate lb serves. One from before generations is left out: its content is
// the only one it had, so the hash of the config says enough, and its balancer needs no push.
func lbCertGens(lb *loadBalancer, certs map[string]*lbCertificate) map[string]int {
	gens := map[string]int{}
	for _, l := range lb.Listeners {
		for _, id := range l.Certificates {
			if c := certs[id]; c.serves() && c.Generation > 0 {
				gens[id] = c.Generation
			}
		}
	}
	return gens
}

// lbGensSeen says that seen, what an appliance was found to serve, is of the contents gens or later ones.
func lbGensSeen(seen, gens map[string]int) bool {
	for id, g := range gens {
		if seen[id] < g {
			return false
		}
	}
	return true
}

// lbCertsSeen counts the appliances of lb: all, the ones that are in order now (up, waiting for no change, and seen with
// the config lb renders to since its certificates have the generations gens, as this release or the one before writes that
// config), and the ones whose VM is gone. holderBehind:
// the one that holds the address is not in order. What the page says and when a delivery ends both go by it, so a
// delivery does not end while the page still asks for another try.
func lbCertsSeen(lb *loadBalancer, gens map[string]int) (total, current, gone int, holderBehind bool) {
	config := lbRender(lb)
	want := []string{lbHash(config), lbHash(pve.LBConfigBefore(config))}
	if !lb.HA {
		if lb.Status == lbStatusActive && slices.Contains(want, lb.AppliedHash) && lbGensSeen(lb.CertGenerations, gens) {
			current = 1
		}
		return 1, current, 0, false
	}
	for _, a := range lb.Appliances {
		if a.State == lbAppUp && !lbAppWaits(a) && slices.Contains(want, a.HAProxyHash) && lbGensSeen(a.CertGenerations, gens) {
			current++
			continue
		}
		if a.State == lbAppGone {
			gone++
		}
		holderBehind = holderBehind || a.HoldsVIP
	}
	return len(lb.Appliances), current, gone, holderBehind
}

// lbCertStateOn is whether the appliances of lb were seen with the config lb renders to, since its certificates have the
// generations gens. enabled: the project is; what was seen before a suspension says nothing of appliances that are paused
// since. fresh: a change of a moment ago may still be on its way.
func lbCertStateOn(lb *loadBalancer, gens map[string]int, enabled, fresh bool) (state, reason string) {
	if !enabled {
		return lbPlaceBehind, "The project is not active: its load balancers get no change until it is, and their VMs may be paused"
	}
	total, current, gone, holderBehind := lbCertsSeen(lb, gens)
	message := strings.TrimSuffix(lb.StatusMessage, ".")
	tryNow := ". " + lbCertTryNow
	if gone > 0 { // another push brings no VM back: the balancer's message says what does
		tryNow = ""
	}
	switch {
	case total > 0 && current == total:
		return lbPlaceCurrent, ""
	case current > 0:
		reason = fmt.Sprintf("Seen on %d of %d appliances", current, total)
		if holderBehind {
			reason += "; the one that holds the address does not serve the current configuration yet"
		}
		if message != "" {
			reason += ". " + message
		}
		return lbPlacePartial, reason + tryNow
	case message != "":
		return lbPlaceBehind, message + tryNow
	case fresh:
		return lbPlaceUpdating, ""
	}
	return lbPlaceBehind, "The load balancer was not seen with it yet" + tryNow
}

// lbCertsLocked runs fn in a transaction that holds the one lock over an owner's certificates and who names them: a save
// of a listener and a delete of a certificate each read the other's side and commit under it. fn makes no call to the
// outside.
func (h *Handler) lbCertsLocked(ctx context.Context, owner string, fn func(ctx context.Context) error) error {
	db := h.lbCerts.DB()
	for _, s := range []*pgdoc.Store{h.lbCerts, db.C("cloudResource")} { // a read of a missing table would end the transaction
		if err := s.Ensure(ctx); err != nil {
			return err
		}
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := db.LockXact(ctx, "lb-certificates:"+owner); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// lbResolveCerts writes each tls and https listener's certificate files into the spec, from the project's
// certificates, and answers them. open false leaves the files' content out (a check of a request needs the names
// alone). certs are the certificates by id. One that is still being issued has no file: it is left out, and a listener
// that names nothing else gets no frontend (pve.renderHAProxy) while the others are served. why is a text for the
// customer when a listener names a certificate the project does not hold.
func (h *Handler) lbResolveCerts(ctx context.Context, projectID string, spec *pve.LBSpec, open bool) (files []pve.LBCertFile, certs map[string]*lbCertificate, why string, err error) {
	if !spec.HasTLS() {
		return nil, nil, "", nil
	}
	if h.lbCerts == nil || h.lbCertKeys == nil {
		return nil, nil, lbCertNoKeyMsg, nil
	}
	// The spec changes only when every certificate was found: a pass that fails leaves the row as it was.
	seen := map[string]*lbCertificate{}
	names := make([][]string, len(spec.Listeners))
	for i, l := range spec.Listeners {
		for _, id := range l.Certificates {
			c := seen[id]
			if c == nil {
				c = &lbCertificate{}
				found, err := h.lbCerts.FindOne(ctx, pgdoc.M{"_id": id, "projectId": projectID}, c)
				if err != nil {
					return nil, nil, "", err
				}
				if !found {
					return nil, nil, fmt.Sprintf("Listener on port %d names a certificate that is not a certificate of this project", l.Port), nil
				}
				seen[id] = c
				if open && !c.waits() {
					f, err := h.lbCertOpen(c)
					if err != nil {
						return nil, nil, "", fmt.Errorf("certificate %s cannot be opened: %w", id, err)
					}
					if !slices.ContainsFunc(files, func(have pve.LBCertFile) bool { return have.Name == f.Name }) {
						files = append(files, f)
					}
				}
			}
			if !c.waits() {
				names[i] = append(names[i], c.File)
			}
		}
	}
	for i := range spec.Listeners {
		spec.Listeners[i].CertFiles = names[i]
	}
	return files, seen, "", nil
}

// lbWaitingRefusal protects what runs: why a save may not put a certificate that is still being issued where clients are
// served now, "" when it may. That is a listener that would lose a certificate with content for it, one whose default (the
// first certificate, for a client that names no other) it would become without another save, or one that is served plain
// and would end TLS. certs are the certificates next names.
func (h *Handler) lbWaitingRefusal(ctx context.Context, projectID string, old, next pve.LBSpec, certs map[string]*lbCertificate) (string, error) {
	waits := func(id string) bool { return certs[id] != nil && certs[id].waits() }
	for _, l := range next.Listeners {
		if !slices.ContainsFunc(l.Certificates, waits) {
			continue
		}
		i := slices.IndexFunc(old.Listeners, func(o pve.LBListener) bool { return o.Port == l.Port && o.Protocol != "udp" })
		if i < 0 {
			continue
		}
		was := old.Listeners[i].Certificates
		if len(was) == 0 {
			return fmt.Sprintf("The listener on port %d is served without TLS, and a certificate it would present is still being issued. Change its protocol when that certificate is active", l.Port), nil
		}
		first := -1 // the default the listener serves
		name := ""
		for j, id := range was {
			c := certs[id]
			if c == nil {
				c = &lbCertificate{}
				if found, err := h.lbCerts.FindOne(ctx, pgdoc.M{"_id": id, "projectId": projectID}, c); err != nil {
					return "", err
				} else if !found {
					continue
				}
			}
			if !c.serves() {
				continue
			}
			if !slices.Contains(l.Certificates, id) {
				return fmt.Sprintf("The listener on port %d is served with certificate %s, and a certificate that is still being issued cannot take its place. Add the new one after %s, and take %s off when the new one is active", l.Port, c.Name, c.Name, c.Name), nil
			}
			if first < 0 {
				first, name = j, c.Name
			}
		}
		if first < 0 {
			continue // nothing is served on it yet
		}
		for _, id := range l.Certificates {
			if !waits(id) {
				break
			}
			if !slices.Contains(was[:first], id) { // one that was before it already is no change
				return fmt.Sprintf("Certificate %s is still being issued and cannot come first on the listener on port %d: clients that name no other certificate would get it in place of %s as soon as it is active. Put it after %s, and move it when it is active",
					certs[id].Name, l.Port, name, name), nil
			}
		}
	}
	return "", nil
}

// lbSpecOnceIssued is spec as it will be when every certificate it waits for has content, for the size check: each
// gets a file name of full length.
func lbSpecOnceIssued(spec pve.LBSpec, certs map[string]*lbCertificate) pve.LBSpec {
	spec.Listeners = slices.Clone(spec.Listeners)
	for i := range spec.Listeners {
		l := &spec.Listeners[i]
		l.CertFiles = slices.Clone(l.CertFiles)
		for _, id := range l.Certificates {
			if c := certs[id]; c != nil && c.waits() {
				l.CertFiles = append(l.CertFiles, strings.Repeat("0", 64))
			}
		}
	}
	return spec
}

// lbApplyCerts is lbResolveCerts for an apply. ok false: a certificate is missing or cannot be opened, the row says
// so, and the appliances keep the config they serve.
func (h *Handler) lbApplyCerts(ctx context.Context, proj *Project, lb *loadBalancer) (files []pve.LBCertFile, ok bool) {
	owner := proj.ID
	if lb.Cluster != nil { // the certificates of a cluster's Services are the cluster's, not the project's
		owner = lbClusterCertOwner(lb.Cluster.ID)
	}
	files, certs, why, err := h.lbResolveCerts(ctx, owner, &lb.LBSpec, true)
	switch {
	case err != nil:
		slog.Warn("load balancer: certificates", "project", proj.ID, "lb", lb.ID, "err", err)
		why = "A certificate of this load balancer cannot be read"
	case why == "":
		lb.certGens = lbCertGens(lb, certs)
		return files, true
	}
	lb.StatusMessage = why + ". The load balancer keeps the configuration it serves until its listeners name certificates of the project"
	if lb.AppliedHash == "" {
		lb.Status = lbStatusError
	}
	return nil, false
}

func (h *Handler) lbCertProject(w http.ResponseWriter, r *http.Request, perm string) (*Project, *user.User, bool) {
	u, ok := h.principal(w, r)
	if !ok {
		return nil, nil, false
	}
	p, ok := h.project(w, r, u, perm)
	if !ok {
		return nil, nil, false
	}
	if h.lbCerts == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, lbCertNoKeyMsg)
		return nil, nil, false
	}
	return p, u, true
}

// lbCertAudit records a certificate's upload, new content or removal by name and fingerprint, which are public.
func (h *Handler) lbCertAudit(u *user.User, p *Project, action string, c *lbCertificate) {
	ev := audit.ClientUserEvent(u.Sub, u.FullName())
	ev.EventContext = audit.ContextProject
	ev.Action = action
	ev.ResourceType = audit.ResourceProject
	ev.ResourceID = p.ID
	ev.ResourceDisplayName = p.Name
	ev.OrganizationID = p.OrganizationID
	ev.ProjectID = p.ID
	ev.ResourceMetadata = map[string]any{"field": "lbCertificate", "certificateId": c.ID, "name": c.Name, "fingerprint": c.Fingerprint}
	ev.Outcome = audit.OutcomeSuccess
	h.audit.LogAsync(ev)
}

func (h *Handler) lbCertList(w http.ResponseWriter, r *http.Request) {
	p, _, ok := h.lbCertProject(w, r, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	var certs []lbCertificate
	if err := h.lbCerts.Find(r.Context(), pgdoc.M{"projectId": p.ID}, &certs, pgdoc.Sort(pgdoc.DescK("createdAt", pgdoc.KTime))); err != nil {
		h.fail(w, err)
		return
	}
	places, err := h.lbCertPlaces(r.Context(), p, certs)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]lbCertView, len(certs))
	for i, c := range certs {
		out[i] = lbCertViewOf(&c, places[c.ID])
	}
	httpx.OK(w, out)
}

func lbCertViewOf(c *lbCertificate, places []lbCertPlace) lbCertView {
	v := lbCertView{ID: c.ID, Name: c.Name, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Generation: c.generation(),
		Status: cmp.Or(c.Status, lbCertActive), LBCertificate: c.LBCertificate, UsedBy: []string{}, Places: []lbCertPlace{}}
	if v.DNSNames == nil { // no content yet
		v.DNSNames = []string{}
	}
	for _, p := range places {
		v.UsedBy, v.Places = append(v.UsedBy, p.Name), append(v.Places, p)
	}
	return v
}

// lbCertAnswer is one certificate with its places. They are read from its project's certificates: a balancer that
// names it may name others too.
func (h *Handler) lbCertAnswer(ctx context.Context, p *Project, id string) (*lbCertView, error) {
	var certs []lbCertificate
	if err := h.lbCerts.Find(ctx, pgdoc.M{"projectId": p.ID}, &certs); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(certs, func(c lbCertificate) bool { return c.ID == id })
	if i < 0 {
		return nil, httpx.NotFound("Certificate not found")
	}
	places, err := h.lbCertPlaces(ctx, p, certs)
	if err != nil {
		return nil, err
	}
	v := lbCertViewOf(&certs[i], places[id])
	return &v, nil
}

func (h *Handler) lbCertGet(w http.ResponseWriter, r *http.Request) {
	p, _, ok := h.lbCertProject(w, r, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	view, err := h.lbCertAnswer(r.Context(), p, chi.URLParam(r, "certId"))
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.OK(w, view)
}

// lbCertRequest is the body of an upload (Name) and of new content (AcceptLostNames, for the certificate as it was at
// Generation).
type lbCertRequest struct {
	Name            string `json:"name"`
	Certificate     string `json:"certificate"`
	PrivateKey      string `json:"privateKey"`
	AcceptLostNames bool   `json:"acceptLostNames"`
	Generation      int    `json:"generation"`
}

func (h *Handler) lbCertCreate(w http.ResponseWriter, r *http.Request) {
	p, u, ok := h.lbCertProject(w, r, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	var req lbCertRequest
	// A body that is not JSON may hold a key: its decode error is not passed on.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*pve.LBMaxCertBundle)).Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("Send a name, the certificate chain and the private key as JSON text fields"))
		return
	}
	c, warnings, err := h.lbCertStore(r.Context(), p.ID, u.Sub, req.Name, req.Certificate, req.PrivateKey)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.lbCertAudit(u, p, audit.ActionCreate, c)
	view := lbCertViewOf(c, nil)
	view.Warnings = warnings
	httpx.OK(w, view)
}

var errLBCertNoKey = httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, lbCertNoKeyMsg)

// lbCertSeal puts bundle, the chain and the key, into the row, sealed to its project and id.
func (h *Handler) lbCertSeal(c *lbCertificate, bundle string) error {
	keyID, blob, err := h.lbCertKeys.Seal([]byte(bundle), lbCertAAD(c.ProjectID, c.ID))
	if errors.Is(err, textcrypt.ErrBlobKey) {
		return errLBCertNoKey
	} else if err != nil {
		return errors.New("the certificate could not be sealed")
	}
	c.KeyID, c.Sealed = keyID, base64.StdEncoding.EncodeToString(blob)
	return nil
}

func (h *Handler) lbCertReplace(w http.ResponseWriter, r *http.Request) {
	p, u, ok := h.lbCertProject(w, r, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	// The balancers of a suspended project take nothing, and where the services sync is off nobody would bring them the
	// new content after the resume: it is refused, as a change of a listener is.
	if err := refuseNewUsage(p); err != nil {
		h.fail(w, err)
		return
	}
	var req lbCertRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*pve.LBMaxCertBundle)).Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("Send the certificate chain and the private key as JSON text fields"))
		return
	}
	accepted := 0
	if req.AcceptLostNames {
		accepted = req.Generation
	}
	id := chi.URLParam(r, "certId")
	c, changed, warnings, err := h.lbCertNewContent(r.Context(), p.ID, id, req.Certificate, req.PrivateKey, accepted)
	if err != nil {
		h.fail(w, err)
		return
	}
	if changed {
		h.lbCertAudit(u, p, audit.ActionUpdate, c)
	}
	// Also for the same content again: a balancer that did not take it in time is asked once more. One that serves it is
	// read and gets no push.
	h.lbCertDeliver(context.WithoutCancel(r.Context()), p, id)
	view, err := h.lbCertAnswer(r.Context(), p, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	view.Warnings = warnings
	httpx.OK(w, view)
}

// lbCertNewContent puts new content under an existing id. It is checked more strictly than an upload, since clients are
// served with it a moment later: it must be valid now and be a server's certificate, and a name the content of before had
// is lost only when the caller says so. lossAcceptedOf is the generation whose names the caller was shown, 0 for none: content
// that came since may have names nobody was asked about. The same content again changes nothing.
func (h *Handler) lbCertNewContent(ctx context.Context, projectID, id, chainPEM, keyPEM string, lossAcceptedOf int) (c *lbCertificate, changed bool, warnings []string, err error) {
	if h.lbCertKeys == nil {
		return nil, false, nil, errLBCertNoKey
	}
	now := time.Now().UTC()
	info, bundle, warnings, refused := pve.CheckLBCertificate(chainPEM, keyPEM, now)
	if refused == "" {
		refused = info.Unfit(now)
	}
	if refused != "" {
		return nil, false, nil, httpx.BadRequest(refused)
	}
	c = &lbCertificate{}
	err = h.lbCertsLocked(ctx, projectID, func(ctx context.Context) error {
		found, err := h.lbCerts.FindOne(ctx, pgdoc.M{"_id": id, "projectId": projectID}, c)
		switch {
		case err != nil:
			return err
		case !found:
			return httpx.NotFound("Certificate not found")
		case c.File == info.File: // the digest of the whole chain, whose first certificate holds the key's public half
			return nil
		}
		// A listener does not know the names its clients ask for, so the certificate is where a lost one can be seen.
		if lost := info.Lacks(c.DNSNames); len(lost) > 0 && lossAcceptedOf != c.generation() {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("The new certificate is not valid for %s, which the one in use is. "+
				"Clients that ask for a name it does not have refuse the connection. Send acceptLostNames: true and generation: %d to replace it all the same", strings.Join(lost, ", "), c.generation())).
				WithDetails(map[string]any{"lostNames": lost, "generation": c.generation()})
		}
		c.LBCertificate, c.Generation, c.UpdatedAt, c.Status = info, c.generation()+1, &now, ""
		if err := h.lbCertSeal(c, bundle); err != nil {
			return err
		}
		changed, err = h.lbCerts.Replace(ctx, id, c)
		return err
	})
	if err != nil {
		return nil, false, nil, err
	}
	return c, changed, warnings, nil
}

// lbCertDeliver brings every load balancer that names certificate id to its content of now, in the background: the
// caller is answered at once, and the certificate's places say how far it is.
func (h *Handler) lbCertDeliver(ctx context.Context, proj *Project, id string) {
	rows, err := h.cloud.FindByProjectAndType(ctx, proj.ID, cloud.TypeLoadBalancer)
	if err != nil {
		slog.Warn("load balancer: balancers of a changed certificate; the next services sync brings it", "project", proj.ID, "certificate", id, "err", err)
		return
	}
	for _, row := range rows {
		lb, err := lbOfRow(&row)
		if err != nil || lb.Cluster != nil || !slices.ContainsFunc(lb.Listeners, func(l pve.LBListener) bool { return slices.Contains(l.Certificates, id) }) {
			continue
		}
		h.lbCertDeliverSoon(ctx, proj, row.ServiceID, row.ExternalID)
	}
}

// lbCertDeliverSoon starts the delivery to one balancer in the background.
func (h *Handler) lbCertDeliverSoon(ctx context.Context, proj *Project, serviceID, externalID string) {
	turn := new(int)
	h.lbRetries.Store("certs-"+externalID, turn) // here, not in the goroutine: the last one asked for takes over
	go h.lbCertDeliverTo(ctx, proj, serviceID, externalID, turn)
}

// lbCertDeliverTo applies one balancer until every appliance is in order with its certificates of now, at the pace and for as
// long as a change that waits is tried (lbRetryEvery, lbRetryTries). An apply can end well and leave an appliance without
// them: it started a stopped one, or the appliance refused the push. After the last try the next change, the same content
// sent again, a saved change or a services sync brings them. A later delivery to the same balancer takes over, with all its tries: it
// looks at every certificate of the balancer. A project that is suspended, a balancer that is gone and one that serves no
// certificate any more end it.
func (h *Handler) lbCertDeliverTo(ctx context.Context, proj *Project, serviceID, externalID string, turn *int) {
	defer lbRecover("certificate", externalID, nil)
	key := "certs-" + externalID
	defer h.lbRetries.CompareAndDelete(key, turn)
	for try := 0; ; try++ {
		if !h.lbCertPass(ctx, proj, serviceID, externalID) {
			return
		}
		if try == lbRetryTries {
			slog.Warn("load balancer: a replaced certificate is not on every appliance after the platform's own retries", "project", proj.ID, "lb", externalID, "tries", lbRetryTries)
			return
		}
		time.Sleep(lbRetryEvery)
		if last, _ := h.lbRetries.Load(key); last != any(turn) {
			return
		}
	}
}

// lbCertPass is one apply of a delivery. again: an appliance that may still take the certificates is not in order.
func (h *Handler) lbCertPass(ctx context.Context, proj *Project, serviceID, externalID string) (again bool) {
	ctx, cancel := context.WithTimeout(ctx, lbLockMaxFor)
	defer cancel()
	es, err := h.esSvc.Get(ctx, serviceID)
	status, waiting := "", false
	if err == nil {
		status, waiting, err = h.lbApplyOnce(ctx, es, proj, externalID)
	}
	if err == nil && (waiting || status == "") {
		return waiting
	}
	if err == nil {
		again, err = h.lbCertsDue(ctx, proj.ID, serviceID, externalID)
	}
	if err != nil {
		slog.Warn("load balancer: apply of a changed certificate", "project", proj.ID, "lb", externalID, "err", err)
		return true
	}
	return again
}

// lbCertsDue: the balancer serves a certificate, and an appliance that is not gone is not in order with those of now. One
// that was seen with them and is down since is due as well: it may have been started a moment ago, and nobody has looked
// whether HAProxy came up on it.
func (h *Handler) lbCertsDue(ctx context.Context, projectID, serviceID, externalID string) (bool, error) {
	row, err := h.cloud.FindByServiceIDAndExternalID(ctx, serviceID, externalID)
	if err != nil || row == nil {
		return false, err
	}
	lb, err := lbOfRow(row)
	if err != nil {
		return false, err
	}
	_, certs, _, err := h.lbResolveCerts(ctx, projectID, &lb.LBSpec, false)
	if err != nil {
		return false, err
	}
	total, current, gone, _ := lbCertsSeen(lb, lbCertGens(lb, certs))
	for _, c := range certs {
		if c.serves() {
			return current+gone < total, nil
		}
	}
	return false, nil
}

// lbCertStore checks an upload and stores it sealed. Its errors are for the customer and hold nothing of the key.
func (h *Handler) lbCertStore(ctx context.Context, projectID, sub, name, chainPEM, keyPEM string) (*lbCertificate, []string, error) {
	if h.lbCerts == nil || h.lbCertKeys == nil {
		return nil, nil, errLBCertNoKey
	}
	if name = strings.TrimSpace(name); !pve.LBNameOK(name) {
		return nil, nil, httpx.BadRequest("Certificate names " + pve.LBNameRule)
	}
	info, bundle, warnings, refused := pve.CheckLBCertificate(chainPEM, keyPEM, time.Now())
	if refused != "" {
		return nil, nil, httpx.BadRequest(refused)
	}
	if n, err := h.lbCerts.Count(ctx, pgdoc.M{"projectId": projectID}); err != nil {
		return nil, nil, err
	} else if n >= lbMaxProjectCerts {
		return nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("A project holds at most %d certificates. Delete one that no listener uses", lbMaxProjectCerts))
	}
	if taken, err := h.lbCerts.Exists(ctx, pgdoc.M{"projectId": projectID, "name": name}); err != nil {
		return nil, nil, err
	} else if taken {
		return nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict, "This project already has a certificate named "+name)
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	c := &lbCertificate{ID: hex.EncodeToString(raw), ProjectID: projectID, Name: name, CreatedAt: &now, CreatedBy: sub, Generation: 1, LBCertificate: info}
	if err := h.lbCertSeal(c, bundle); err != nil {
		return nil, nil, err
	}
	if _, err := h.lbCerts.InsertOne(ctx, c); err != nil {
		return nil, nil, err
	}
	return c, warnings, nil
}

func (h *Handler) lbCertDelete(w http.ResponseWriter, r *http.Request) {
	p, u, ok := h.lbCertProject(w, r, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	c, err := h.lbCertRemove(r.Context(), p.ID, chi.URLParam(r, "certId"))
	if err != nil {
		h.fail(w, err)
		return
	}
	h.lbCertAudit(u, p, audit.ActionDelete, c)
	httpx.OK(w, map[string]any{})
}

// lbCertRemove deletes a certificate no listener names, under the lock a save of a listener takes.
func (h *Handler) lbCertRemove(ctx context.Context, projectID, id string) (*lbCertificate, error) {
	c := &lbCertificate{}
	return c, h.lbCertsLocked(ctx, projectID, func(ctx context.Context) error {
		found, err := h.lbCerts.FindOne(ctx, pgdoc.M{"_id": id, "projectId": projectID}, c)
		if err != nil {
			return err
		}
		if !found {
			return httpx.NotFound("Certificate not found")
		}
		used, err := h.lbCertsUsed(ctx, projectID)
		if err != nil {
			return err
		}
		if lbs := used[id]; len(lbs) > 0 {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, "This certificate is used by a listener of load balancer "+strings.Join(lbs, ", ")+". Take it off the listener first")
		}
		_, err = h.lbCerts.DeleteOne(ctx, pgdoc.M{"_id": id, "projectId": projectID})
		return err
	})
}
