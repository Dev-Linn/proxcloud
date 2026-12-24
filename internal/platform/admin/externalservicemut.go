package admin

// externalservicemut.go serves the MUTATIONS of the external-service surface
// (/api/v1/admin/service). The reads (serviceList / serviceByID / projectServices) live in
// handler.go and the live provider reads (os-images, os-flavors, volume/types, regions,
// public-networks, gpu-info …) in cloudadmin.go; none of those is re-registered here.
//
// Flow:
//
//	POST /object-store/test   = check an object-store endpoint and admin key, storing nothing
//	POST /{id}/object-store/test = the same check on a stored row, with its stored key
//	create(es)                = persist the operator-supplied doc (secret encrypted). Live validation only for a
//	                            PUBLIC ceph-s3 row and for a further Proxmox provider (proxmoxproviders.go); for others
//	                            the Connection tab's Test button probes the provider
//	update(id,es)             = look up → merge connection fields → save (same checks when the connection changed)
//	delete(id)                = in-use guards (project/user/cloudResource → exact 400s)
//	                            THEN look up (404 if absent) → delete
//	PUT /{id}/update          = look up (404 if absent) → same merge → save
//	the field-set PUTs        = look up (404 if absent) → mutate one stored config field → save:
//	    /{id}/quota               config.provisioning.quota = body
//	    /{id}/features            config.features = body (+ enabledConsoleTypes when present)
//	    /{id}/configuration       name, status
//	    /{id}/metrics-config      config.metrics (+ encrypted prometheus credentials)
//
// The externalService doc carries `secret` (provider credentials, encrypted at rest); every
// response that returns the doc strips it via shapeExternalService (handler.go).
//
// Mutations gate on ADMIN_SERVICE_MANAGE (admin:service:manage). Audit events are also written
// — deferred this pass (// TODO(audit)).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/internal/cloud/powerdns"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const externalServiceManagePerm = "admin:service:manage"

const externalServiceCollection = "externalService"

// routeExternalServiceMut registers ONLY the external-service mutation routes. The {id} param
// name reuses the one handler.go already uses on /service/{id} and its sub-paths (chi requires a
// single param name at a given path position).
func (h *Handler) routeExternalServiceMut(r chi.Router) {
	r.Post("/service", h.externalServiceCreate)
	r.Post("/service/object-store/test", h.objectStoreTest)
	r.Post("/service/{id}/object-store/test", h.objectStoreTestStored)
	r.Put("/service/{id}", h.externalServiceUpdate)
	r.Delete("/service/{id}", h.externalServiceDelete)
	// the no-provision re-save (PUT /{id}/update) — get-or-404 then merge + resave.
	r.Put("/service/{id}/update", h.externalServiceUpdateNoProvision)
	// field-set PUTs — persist one stored config field, then return the shaped doc.
	r.Put("/service/{id}/quota", h.externalServiceUpdateQuota)
	r.Put("/service/{id}/features", h.externalServiceUpdateFeatures)
	r.Put("/service/{id}/configuration", h.externalServiceUpdateConfiguration)
	// config.attachToNewProjects only (the rest of config is kept as stored).
	r.Put("/service/{id}/attach-policy", h.externalServiceUpdateAttachPolicy)
	// usage-metrics source (prometheus | none) + prometheus connection config; the
	// POST probes the configured prometheus endpoint live (metricstest.go).
	r.Put("/service/{id}/metrics-config", h.externalServiceUpdateMetricsConfig)
	r.Post("/service/{id}/metrics-test", h.externalServiceMetricsTest)
	h.routeSandboxProvider(r)
}

// serviceNotFoundErr is the 404 returned when a service id is not found
// ("Service not found: %s", interpolated, no trailing space). All the field-set PUTs (and PUT
// /{id}/update) resolve the doc by id → this 404 when absent.
func serviceNotFoundErr(id string) *httpx.HTTPError {
	return httpx.NotFound(fmt.Sprintf("Service not found: %s", id))
}

// kamajiRemovedKeysErr refuses a kamaji config that still sets a key of the tenant-side proxmox-csi controller, so an
// operator learns it no longer does anything instead of finding out from a cluster without volumes.
func kamajiRemovedKeysErr(cfg map[string]any) *httpx.HTTPError {
	if cfg["provider"] != "kamaji" {
		return nil
	}
	keys := externalservice.KamajiRemovedKeys(cfg)
	if len(keys) == 0 {
		return nil
	}
	return httpx.BadRequest("config.cluster." + strings.Join(keys, ", config.cluster.") + " no longer exist: tenant block " +
		"volumes go through the CSI gateway and no PVE address is given to tenants. Remove them from the cluster block " +
		"and send it again (docs/managed-k8s.md)")
}

// kamajiClusterErr refuses a kamaji cluster block whose worker repair or worker firewall value cannot be used: read as
// sent, a 30 second startup timeout deletes machines that are still cloning, and "yes" for the firewall means off.
// It also refuses a new allowedCidrs entry Kubernetes 1.36 would refuse (storedCluster: the block being replaced, nil
// on a create).
func kamajiClusterErr(cfg map[string]any, storedCluster any) *httpx.HTTPError {
	if cfg["provider"] != "kamaji" {
		return nil
	}
	if problems := externalservice.KamajiClusterProblems(cfg); len(problems) > 0 {
		return httpx.BadRequest(strings.Join(problems, ". "))
	}
	if err := externalservice.KamajiAllowedCIDRsErr(cfg, storedCluster); err != nil {
		return httpx.BadRequest(err.Error())
	}
	cl, _ := cfg["cluster"].(map[string]any)
	if v, ok := cl["proxmoxServiceId"]; ok {
		if _, text := v.(string); !text {
			return httpx.BadRequest(`config.cluster.proxmoxServiceId must be the id of a Proxmox provider, or "" for none`)
		}
	}
	return nil
}

// kamajiLoadBalancerErr checks config.cluster.loadBalancer when a save sets or changes it: an active flavor, and a
// public network with a gateway on a plain bridge (two appliances cannot share an address on an SDN vnet) on the
// workers' compute provider: config.cluster.proxmoxServiceId, or every Proxmox provider that lists it when that is
// empty. A block the save leaves as stored is not checked again.
func (h *Handler) kamajiLoadBalancerErr(ctx context.Context, cfg map[string]any, storedCluster any) *httpx.HTTPError {
	if cfg["provider"] != "kamaji" {
		return nil
	}
	cl, _ := cfg["cluster"].(map[string]any)
	lb, _ := cl["loadBalancer"].(map[string]any)
	old, _ := storedCluster.(map[string]any)
	if lb == nil || reflect.DeepEqual(lb, old["loadBalancer"]) {
		return nil
	}
	bad := func(msg string) *httpx.HTTPError { return httpx.BadRequest("config.cluster.loadBalancer: " + msg) }
	netID, flavorID := str(lb["publicNetworkId"]), str(lb["flavorId"])
	if h.pveFlavors != nil {
		if fl, err := h.pveFlavors.Get(ctx, flavorID); err != nil || fl == nil || !fl.Active {
			return bad("flavor " + flavorID + " is not an active flavor")
		}
	}
	if h.esSvc == nil {
		return nil
	}
	var computes []externalservice.ExternalService
	id := str(cl["proxmoxServiceId"])
	if old != nil && id == str(old["proxmoxServiceId"]) { // the save may change it by the address
		var err error
		if id, _, err = h.movedKamajiCompute(ctx, map[string]any{"cluster": old}, cfg); err != nil {
			return bad("the providers cannot be read: " + err.Error())
		}
	}
	if id != "" {
		es, err := h.esSvc.Get(ctx, id)
		if err != nil {
			return bad("the compute provider " + id + " cannot be read: " + err.Error())
		}
		computes = append(computes, *es)
	} else {
		all, err := h.esSvc.List(ctx)
		if err != nil {
			return bad("the providers cannot be read: " + err.Error())
		}
		computes = all
	}
	found := false
	for i := range computes {
		es := &computes[i]
		if !es.IsProxmox() {
			continue
		}
		for _, pn := range es.PVENetworkConfig().PublicNetworks {
			if pn.ID != netID {
				continue
			}
			found = true
			if pn.Gateway == "" {
				return bad("public network " + netID + " of provider " + es.ID + " has no gateway, which a load balancer's address needs")
			}
			if h.pveFor == nil {
				continue
			}
			ps, err := h.pveFor(es)
			if err != nil {
				return bad("provider " + es.ID + " cannot be reached to check public network " + netID + ": " + err.Error())
			}
			if _, vnet, err := ps.SDNZoneOf(ctx, pn.ID); err != nil {
				return bad("provider " + es.ID + " cannot be reached to check public network " + netID + ": " + err.Error())
			} else if vnet {
				return bad("public network " + netID + " is an SDN vnet on provider " + es.ID + ", and the two appliances of a balancer cannot share an address there: use a plain bridge")
			}
		}
	}
	if !found {
		return bad("no Proxmox provider of the workers has public network " + netID)
	}
	return nil
}

// kamajiCompute is config.cluster.proxmoxServiceId of a provider's config.
func kamajiCompute(cfg map[string]any) string {
	cl, _ := cfg["cluster"].(map[string]any)
	return str(cl[externalservice.ProxmoxServiceIDKey])
}

// kamajiComputeErr refuses a config.cluster.proxmoxServiceId that names no Proxmox provider. Only under
// externalservice.PVEProvidersLock.
func (h *Handler) kamajiComputeErr(ctx context.Context, cfg map[string]any) error {
	id := kamajiCompute(cfg)
	if cfg["provider"] != "kamaji" || id == "" || h.esSvc == nil {
		return nil
	}
	es, err := h.esSvc.Get(ctx, id)
	if err != nil {
		return httpx.BadRequest("config.cluster.proxmoxServiceId: the provider " + id + " cannot be read: " + err.Error())
	}
	if !es.IsProxmox() {
		return httpx.BadRequest("config.cluster.proxmoxServiceId: " + es.Name + " is not a Proxmox provider")
	}
	return nil
}

// movedKamajiCompute is the Proxmox provider of the Kubernetes provider config cfg that is about to replace stored and says
// nothing about it: the one stored names, or where the Proxmox API address changes (moved) the one that has the new address,
// "" when that cannot be told. A name that outlived its address would give a cluster tokens of one Proxmox and the address
// of another.
func (h *Handler) movedKamajiCompute(ctx context.Context, stored, cfg map[string]any) (id string, moved bool, err error) {
	id = kamajiCompute(stored)
	was, _ := stored["cluster"].(map[string]any)
	block, _ := cfg["cluster"].(map[string]any)
	if cfg["provider"] != "kamaji" || h.esSvc == nil || externalservice.SamePVEAddress(str(was["pveApiUrl"]), str(block["pveApiUrl"])) {
		return id, false, nil
	}
	id, err = h.esSvc.KamajiComputeMoved(ctx, &externalservice.ExternalService{Config: cfg}, id)
	return id, true, err
}

// newKubernetes returns how to store a new Kubernetes provider: the Proxmox provider it belongs to goes in with it when it
// names none and that can be told, and one that it names is there when it is stored.
func (h *Handler) newKubernetes(cfg map[string]any, insert func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		return h.compared(ctx, func(ctx context.Context) error {
			if cl, _ := cfg["cluster"].(map[string]any); cl != nil && kamajiCompute(cfg) == "" {
				id, err := h.esSvc.KamajiComputeFor(ctx, &externalservice.ExternalService{Config: cfg})
				if err != nil {
					return err
				}
				if id != "" {
					cl[externalservice.ProxmoxServiceIDKey] = id
				}
			}
			if err := h.kamajiComputeErr(ctx, cfg); err != nil {
				return err
			}
			return insert(ctx)
		})
	}
}

// externalServiceCreate persists the operator-supplied doc (secret encrypted). Only a PUBLIC ceph-s3 row is checked
// live (checkPublicCeph); others are exercised by the detail page's Test connection and the live provider reads.
func (h *Handler) externalServiceCreate(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.WriteError(w, httpx.BadRequest("Invalid request body"))
		return
	}
	if cfg, _ := body["config"].(map[string]any); cfg[platformlife.ProviderMarker] != nil && cfg[platformlife.ProviderMarker] != "" {
		httpx.WriteError(w, httpx.BadRequest("config."+platformlife.ProviderMarker+" is set by a managed-services run only"))
		return
	}
	doc, err := h.createExternalService(r.Context(), body)
	if httpx.WriteError(w, err) {
		return
	}
	// TODO(audit): write an admin audit event when a service is created.
	shapeExternalService(doc) // strips secret, _id→id
	httpx.OK(w, doc)
}

func providerRegionErr(cfg, stored pgdoc.M) *httpx.HTTPError {
	rawRegion, setsRegion := cfg["region"]
	rawRegions, setsRegions := cfg["regions"]
	if !setsRegion && !setsRegions {
		return nil // Allow unrelated edits to older providers with several regions.
	}
	if !setsRegion {
		rawRegion = stored["region"]
	}
	if !setsRegions {
		rawRegions = stored["regions"]
	}
	if err := externalservice.ValidateProviderRegion(rawRegion, rawRegions); err != nil {
		return httpx.BadRequest(err.Error())
	}
	return nil
}

// createExternalService validates and stores a new provider row from a POST /admin/service body and answers the
// stored document (secret encrypted, `_id` set). The handler and a platform run's stage 10 share it.
func (h *Handler) createExternalService(ctx context.Context, body map[string]any) (pgdoc.M, error) {
	name, _ := body["name"].(string)
	if name == "" {
		return nil, httpx.BadRequest("Name is required")
	}
	if herr := platformOnlySecretErr(body["secret"]); herr != nil {
		return nil, herr
	}
	doc := pgdoc.M{}
	for k, v := range body {
		if k == "id" || k == "_id" || k == "_class" {
			continue
		}
		doc[k] = v
	}
	if _, ok := doc["type"]; !ok {
		doc["type"] = "CLOUD"
	}
	if _, ok := doc["status"]; !ok {
		doc["status"] = "PUBLIC"
	}
	answers := takeAnswers(doc)
	cfg, _ := doc["config"].(map[string]any)
	if herr := providerRegionErr(cfg, nil); herr != nil {
		return nil, herr
	}
	if herr := h.locationErr(ctx, cfg); herr != nil {
		return nil, herr
	}
	if cfg["provider"] == "truenas" {
		if _, err := externalservice.ParseSNATSources(cfg["snatSources"]); err != nil {
			return nil, httpx.BadRequest(err.Error())
		}
	}
	if cfg["provider"] == "powerdns" {
		if _, err := powerdns.OwnershipResolvers(cfg["ownershipResolvers"]); err != nil {
			return nil, httpx.BadRequest(err.Error())
		}
	}
	if herr := kamajiRemovedKeysErr(cfg); herr != nil {
		return nil, herr
	}
	if herr := kamajiClusterErr(cfg, nil); herr != nil {
		return nil, herr
	}
	if herr := h.kamajiLoadBalancerErr(ctx, cfg, nil); herr != nil {
		return nil, herr
	}
	if cfg["provider"] == "proxmox" {
		if err := externalservice.ValidatePVENetwork(cfg["network"], nil); err != nil {
			return nil, httpx.BadRequest(err.Error())
		}
	}
	if err := externalservice.ValidateAttachPolicy(cfg); err != nil {
		return nil, httpx.BadRequest(err.Error())
	}
	insert := func(ctx context.Context) error { return h.repo.InsertDocKeepID(ctx, externalServiceCollection, doc) }
	switch {
	case h.esSvc == nil:
	case cfg["provider"] == "kamaji":
		insert = h.newKubernetes(cfg, insert)
	case cfg["provider"] == "proxmox":
		var herr *httpx.HTTPError
		if insert, herr = h.newProxmox(ctx, doc, answers, insert); herr != nil { // before the secret is encrypted: it asks the cluster
			return nil, herr
		}
	}
	// Stable string _id (String-id convention — same shape as the seeded provider docs;
	// projects reference the service by this id string).
	doc["_id"] = pgdoc.NewID()
	doc["createdAt"] = time.Now().UTC()
	// Encrypt the whole (all-new, plaintext) secret sub-document before it reaches the datastore so cloud
	// credentials are never stored at rest — symmetric with the decrypt on the read path.
	if sec, ok := doc["secret"]; ok && h.esSvc != nil {
		doc["secret"] = h.esSvc.EncryptSecret(sec)
	}
	if herr := h.checkObjectStoreRow(ctx, doc); herr != nil {
		return nil, herr
	}
	if herr := h.checkSandboxGoLive(ctx, doc); herr != nil {
		return nil, herr
	}
	if err := insert(ctx); err != nil {
		return nil, err
	}
	return doc, nil
}

// objectStoreTest proves an object-store connection before it is stored (POST /service/object-store/test): the
// installer calls it ahead of registering a row. A failed check is a 400 with the reason, like the Proxmox connection
// test. A blank provider means ceph-s3, which is what the installer's callers send.
func (h *Handler) objectStoreTest(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	var body struct {
		Provider       string `json:"provider"`
		S3Endpoint     string `json:"s3Endpoint"`
		AdminAPIURL    string `json:"adminApiUrl"`
		Region         string `json:"region"`
		AdminAccessKey string `json:"adminAccessKey"`
		AdminSecretKey string `json:"adminSecretKey"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.WriteError(w, httpx.BadRequest("Invalid request body"))
		return
	}
	if herr := checkObjectStore(r.Context(), body.Provider, client.ObjectStoreConfig{
		S3Endpoint: body.S3Endpoint, AdminURL: body.AdminAPIURL, Region: body.Region,
		AdminAccessKey: body.AdminAccessKey, AdminSecretKey: body.AdminSecretKey,
	}); herr != nil {
		httpx.WriteError(w, herr)
		return
	}
	httpx.OK(w, map[string]any{"ok": true})
}

// objectStoreTestStored runs the same check on a stored row (POST /service/{id}/object-store/test), with its stored key,
// which the API never returns to the console.
func (h *Handler) objectStoreTestStored(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	id := chi.URLParam(r, "id")
	doc, err := h.repo.FindDoc(r.Context(), externalServiceCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	if doc == nil {
		httpx.WriteError(w, serviceNotFoundErr(id))
		return
	}
	es := h.objectStoreOf(doc)
	if es == nil {
		httpx.WriteError(w, httpx.BadRequest("This provider is not an object store"))
		return
	}
	if herr := checkObjectStore(r.Context(), es.Provider(), es.CephConfig("", "", "", "")); herr != nil {
		httpx.WriteError(w, herr)
		return
	}
	httpx.OK(w, map[string]any{"ok": true})
}

// errObjectStoreCheck marks the HTTPError of a live object-store connection check, so PlatformRegister can tell a
// store that does not answer yet (the next look retries) from a refused row (a conflict).
var errObjectStoreCheck = errors.New("object store check")

func checkObjectStore(ctx context.Context, provider string, cfg client.ObjectStoreConfig) *httpx.HTTPError {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := client.CheckObjectStore(ctx, provider, cfg); err != nil {
		return httpx.BadRequest("Object store check failed: " + err.Error()).WithCause(fmt.Errorf("%w: %v", errObjectStoreCheck, err))
	}
	return nil
}

// objectStoreOf reads a doc as an object-store provider with its secret decrypted; nil for any other provider.
func (h *Handler) objectStoreOf(doc pgdoc.M) *externalservice.ExternalService {
	cfg, _ := doc["config"].(map[string]any)
	es := &externalservice.ExternalService{Config: cfg, Secret: doc["secret"]}
	if !es.IsObjectStore() {
		return nil
	}
	if h.esSvc != nil {
		h.esSvc.Decrypt(es)
	}
	return es
}

// checkObjectStoreRow proves an object-store row of any status: bootstrap provisions every one that is not disabled, and
// a DISABLED row can be turned on later.
func (h *Handler) checkObjectStoreRow(ctx context.Context, doc pgdoc.M) *httpx.HTTPError {
	es := h.objectStoreOf(doc)
	if es == nil {
		return nil
	}
	return checkObjectStore(ctx, es.Provider(), es.CephConfig("", "", "", ""))
}

// objectStoreConnection is what checkObjectStoreRow's answer depends on, so a write that leaves it alone (quota, features)
// still works while the store is down.
func objectStoreConnection(doc pgdoc.M) string {
	cfg, _ := doc["config"].(map[string]any)
	b, _ := json.Marshal([]any{cfg["provider"], cfg["s3Endpoint"], cfg["adminApiUrl"], cfg["region"], doc["secret"]})
	return string(b)
}

// externalServiceUpdate is the update path (PUT /service/{id} — the Connection-tab Save): persist
// the edited connection fields (name/status/defaultPricePlan/config/secret). Live validation only for an object store
// whose connection changed or that is turned on, and for a new address of a Proxmox provider beside another one.
func (h *Handler) externalServiceUpdate(w http.ResponseWriter, r *http.Request) {
	// TODO(audit): UPDATE PLATFORM audit event
	h.serviceFieldSet(w, r, h.applyServiceConnectionBody)
}

// applyServiceConnectionBody merges the editable ExternalService fields from the request body onto
// the stored doc: name/status/defaultPricePlan, config (overlay top-level keys so fields the form
// omits — e.g. features/templates — are preserved), and secret (merge only NON-blank values so a
// masked/empty password field never clobbers the stored credential).
func (h *Handler) applyServiceConnectionBody(req *http.Request, doc pgdoc.M) *httpx.HTTPError {
	var body map[string]any
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return httpx.BadRequest("Invalid request body")
	}
	// Checked before anything is merged: a refused body leaves the stored doc as it was.
	if herr := platformOnlySecretErr(body["secret"]); herr != nil {
		return herr
	}
	c, _ := body["config"].(map[string]any)
	stored, _ := doc["config"].(map[string]any)
	if herr := providerRegionErr(c, stored); herr != nil {
		return herr
	}
	if herr := h.locationErr(req.Context(), c); herr != nil {
		return herr
	}
	if herr := kindChangeErr(c, stored); herr != nil {
		return herr
	}
	delete(c, platformlife.ProviderMarker) // the console sends it back as it read it; only a run sets it
	keepOmittedLocation(c, stored)
	for _, k := range answerKeys { // for serviceFieldSet, which takes them out of the doc again
		if v, ok := body[k]; ok {
			doc[k] = v
		}
	}
	for _, k := range []string{"name", "status", "defaultPricePlan"} {
		if v, ok := body[k]; ok {
			doc[k] = v
		}
	}
	if c != nil {
		// Checked before the merge: a bad value must leave the stored doc as it was.
		if err := externalservice.ValidateAttachPolicy(c); err != nil {
			return httpx.BadRequest(err.Error())
		}
		dropGatewayTokenID(c, body["secret"])
		cfg := ensureConfig(doc)
		storedNetwork, storedCluster := cfg["network"], cfg["cluster"]
		for k, v := range c {
			cfg[k] = v
		}
		if _, ok := c["cluster"]; ok { // the body's cluster block replaced the stored one
			if herr := kamajiRemovedKeysErr(cfg); herr != nil {
				return herr
			}
			if herr := kamajiClusterErr(cfg, storedCluster); herr != nil {
				return herr
			}
			if herr := h.kamajiLoadBalancerErr(req.Context(), cfg, storedCluster); herr != nil {
				return herr
			}
		}
		// Only a body with a network block, and only for a problem the stored block does not have already.
		if raw, ok := c["network"]; ok && cfg["provider"] == "proxmox" {
			if err := externalservice.ValidatePVENetwork(raw, storedNetwork); err != nil {
				return httpx.BadRequest(err.Error())
			}
		}
		if raw, ok := c["storageProfiles"]; ok && cfg["provider"] == "proxmox" {
			if herr := h.validatePVEStorageProfiles(req, cfg, raw); herr != nil {
				return herr
			}
		}
		if id, ok := c["csiGatewayTokenId"]; ok && id == "" {
			delete(ensureMap(doc, "secret"), "csiGatewaySecret") // the token is taken away: its secret goes with it
		}
		if cfg["provider"] == "powerdns" {
			if _, err := powerdns.OwnershipResolvers(cfg["ownershipResolvers"]); err != nil {
				return httpx.BadRequest(err.Error())
			}
		}
		if cfg["provider"] == "truenas" {
			if _, err := externalservice.ParseSNATSources(c["snatSources"]); err != nil {
				return httpx.BadRequest(err.Error())
			}
		}
	}
	if s, ok := body["secret"].(map[string]any); ok {
		secret := ensureMap(doc, "secret")
		for k, v := range s {
			if str, isStr := v.(string); isStr && str == "" {
				continue // skip blank (masked password field) — keep the stored value
			}
			// Encrypt each NEWLY-supplied value before it lands in the datastore. Only new values are
			// encrypted — the stored (already-ciphertext) values are left untouched above, so a
			// re-save never double-encrypts them. Symmetric with the decrypt on read.
			if h.esSvc != nil {
				secret[k] = h.esSvc.EncryptSecret(v)
			} else {
				secret[k] = v
			}
		}
	}
	return nil
}

// externalServiceDelete runs the three in-use guards (exact 400 strings, in order: projects →
// users → cloud resources), then looks up by id (404 if absent) and deletes. The deletion is pure
// datastore (delete has NO live cloud teardown) → faithful. Returns a 200 with an empty body on
// success.
func (h *Handler) externalServiceDelete(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	id := chi.URLParam(r, "id")
	// In use if any project references this service via services.serviceId.
	inUse, err := h.repo.externalServiceInUse(r.Context(), "project", id)
	if httpx.WriteError(w, err) {
		return
	}
	if inUse {
		httpx.WriteError(w, httpx.BadRequest("External service is in use for some projects"))
		return
	}
	// In use if any user references this service via services.serviceId.
	inUse, err = h.repo.externalServiceInUse(r.Context(), "users", id)
	if httpx.WriteError(w, err) {
		return
	}
	if inUse {
		httpx.WriteError(w, httpx.BadRequest("External service is in use for some users"))
		return
	}
	// In use if any cloud resource references this service.
	inUse, err = h.repo.externalServiceInUse(r.Context(), "cloudResource", id)
	if httpx.WriteError(w, err) {
		return
	}
	if inUse {
		httpx.WriteError(w, httpx.BadRequest("External service is in use for some cloud resources"))
		return
	}
	err = h.compared(r.Context(), func(ctx context.Context) error {
		// In use if another provider belongs to this Proxmox cluster: its link would name nothing. A disabled one counts too.
		if h.esSvc != nil {
			names, err := h.esSvc.NamedBy(ctx, id)
			if err != nil {
				return err
			}
			if len(names) > 0 {
				return httpx.BadRequest("External service is in use for some providers: " + strings.Join(names, ", ") +
					". Delete them first, or save another id, or an empty one, as their proxmoxServiceId")
			}
		}
		// Look up by id (404 if absent), then delete (pure datastore, faithful).
		existing, err := h.repo.FindDoc(ctx, externalServiceCollection, id)
		if err != nil {
			return err
		}
		if existing == nil {
			return serviceNotFoundErr(id)
		}
		_, err = h.repo.DeleteDoc(ctx, externalServiceCollection, id)
		return err
	})
	if httpx.WriteError(w, err) {
		return
	}
	// TODO(audit): DELETE PLATFORM audit event
	// a 200 with no body.
	w.WriteHeader(http.StatusOK)
}

// externalServiceUpdateNoProvision handles PUT /{id}/update: look up by id (404 if absent) →
// persist the edited connection fields (same merge as the Connection-tab Save) → save. No cloud
// call (this is the no-provision update path).
func (h *Handler) externalServiceUpdateNoProvision(w http.ResponseWriter, r *http.Request) {
	h.serviceFieldSet(w, r, h.applyServiceConnectionBody)
}

// externalServiceUpdateQuota handles PUT /{id}/quota: config.provisioning.quota = body (the whole
// quota object is stored; nothing is pushed to the provider from here).
func (h *Handler) externalServiceUpdateQuota(w http.ResponseWriter, r *http.Request) {
	h.serviceFieldSet(w, r, func(req *http.Request, doc pgdoc.M) *httpx.HTTPError {
		var body json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return httpx.BadRequest("Invalid request body")
		}
		cfg := ensureConfig(doc)
		prov := ensureMap(cfg, "provisioning")
		prov["quota"] = rawJSON(body)
		return nil
	})
}

// externalServiceUpdateFeatures handles PUT /{id}/features:
// config.features = body (+ config.enabledConsoleTypes = features.enabledConsoleTypes when present).
func (h *Handler) externalServiceUpdateFeatures(w http.ResponseWriter, r *http.Request) {
	h.serviceFieldSet(w, r, func(req *http.Request, doc pgdoc.M) *httpx.HTTPError {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return httpx.BadRequest("Invalid request body")
		}
		cfg := ensureConfig(doc)
		cfg["features"] = body
		// Copy enabledConsoleTypes onto config when the body carries it.
		if v, ok := body["enabledConsoleTypes"]; ok && v != nil {
			cfg["enabledConsoleTypes"] = v
		}
		return nil
	})
}

// externalServiceUpdateConfiguration handles PUT /{id}/configuration:
// name = body.name, status = body.status (the rest of the stored doc is preserved).
func (h *Handler) externalServiceUpdateConfiguration(w http.ResponseWriter, r *http.Request) {
	h.serviceFieldSet(w, r, func(req *http.Request, doc pgdoc.M) *httpx.HTTPError {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return httpx.BadRequest("Invalid request body")
		}
		doc["name"] = body["name"]
		doc["status"] = body["status"]
		return nil
	})
}

// externalServiceUpdateAttachPolicy handles PUT /{id}/attach-policy: {"attachToNewProjects": true|false} sets
// config.attachToNewProjects and nothing else, as a single-key write in the database (no read-modify-replace of the
// doc: a connection save landing at the same time is neither reverted nor reverts this). It is not a connection or
// status change, so the object-store and sandbox go-live checks do not apply. A missing or non-boolean value is a 400
// and stores nothing.
func (h *Handler) externalServiceUpdateAttachPolicy(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	v, herr := decodeAttachPolicy(r)
	if herr != nil {
		httpx.WriteError(w, herr)
		return
	}
	id := chi.URLParam(r, "id")
	ok, err := h.repo.SetAttachPolicy(r.Context(), id, v)
	if httpx.WriteError(w, err) {
		return
	}
	if !ok {
		httpx.WriteError(w, serviceNotFoundErr(id))
		return
	}
	doc, err := h.repo.FindDoc(r.Context(), externalServiceCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	if doc == nil {
		httpx.WriteError(w, serviceNotFoundErr(id))
		return
	}
	shapeExternalService(doc)
	httpx.OK(w, doc)
}

// decodeAttachPolicy reads {"attachToNewProjects": bool} and nothing else.
func decodeAttachPolicy(req *http.Request) (bool, *httpx.HTTPError) {
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(req.Body, 4<<10)).Decode(&body); err != nil {
		return false, httpx.BadRequest("Invalid request body")
	}
	for k := range body {
		if k != externalservice.AttachPolicyKey {
			return false, httpx.BadRequest("Only " + externalservice.AttachPolicyKey + " can be set here")
		}
	}
	v, ok := body[externalservice.AttachPolicyKey].(bool)
	if !ok {
		return false, httpx.BadRequest(externalservice.AttachPolicyKey + " must be true or false")
	}
	return v, nil
}

// SetAttachPolicy writes config.attachToNewProjects alone (jsonb_set on the stored doc; a doc without a config object
// gets one). False when there is no such provider.
func (r *Repo) SetAttachPolicy(ctx context.Context, id string, on bool) (bool, error) {
	tag, err := r.db.Pool.Exec(ctx, `UPDATE "externalService" SET doc=jsonb_set(
	   CASE WHEN jsonb_typeof(doc->'config')='object' THEN doc ELSE jsonb_set(doc,'{config}','{}'::jsonb,true) END,
	   '{config,`+externalservice.AttachPolicyKey+`}',to_jsonb($2::boolean),true) WHERE id=$1`, id, on)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return false, nil
		}
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// externalServiceUpdateMetricsConfig handles PUT /{id}/metrics-config:
// config.metrics = {source, prometheus:{…}} plus, when supplied, the encrypted credential
// leaves secret.prometheusBasicPassword / secret.prometheusBearerToken (blank = leave the
// stored value unchanged, the connection-save convention; "-" = clear). The response strips
// `secret` via shapeExternalService like every other field-set PUT.
func (h *Handler) externalServiceUpdateMetricsConfig(w http.ResponseWriter, r *http.Request) {
	h.serviceFieldSet(w, r, h.applyMetricsConfig)
}

// applyMetricsConfig is the metrics-config apply closure, named so the validation matrix is
// unit-testable without the repo. Semantics: config.metrics is MERGED, not replaced — a
// source-only toggle (the natural payload for switching to none and back) must not
// discard the stored prometheus connection config. When the effective source is prometheus,
// a usable URL must exist (supplied now or already stored) — otherwise the failure would
// surface as hourly per-server job errors with traffic silently unbilled, exactly what the
// /metrics-test probe exists to prevent.
func (h *Handler) applyMetricsConfig(req *http.Request, doc pgdoc.M) *httpx.HTTPError {
	var body struct {
		Source     string `json:"source"`
		Prometheus *struct {
			URL            string            `json:"url"`
			Schema         string            `json:"schema"`
			Headers        map[string]string `json:"headers"`
			BasicUser      string            `json:"basicUser"`
			InsecureTLS    bool              `json:"insecureTls"`
			CACert         string            `json:"caCert"`
			TimeoutSeconds int               `json:"timeoutSeconds"`
		} `json:"prometheus"`
		PrometheusAuth *struct {
			BasicPassword string `json:"basicPassword"`
			BearerToken   string `json:"bearerToken"`
		} `json:"prometheusAuth"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return httpx.BadRequest("Invalid request body")
	}
	switch body.Source {
	case externalservice.MetricsSourcePrometheus, externalservice.MetricsSourceNone, externalservice.MetricsSourcePVE:
	default:
		return httpx.BadRequest("source must be one of: pve, prometheus, none")
	}
	cfg := ensureConfig(doc)
	metricsCfg := ensureMap(cfg, "metrics")
	metricsCfg["source"] = body.Source
	if body.Prometheus != nil {
		p := body.Prometheus
		if p.URL != "" && !strings.HasPrefix(p.URL, "http://") && !strings.HasPrefix(p.URL, "https://") {
			return httpx.BadRequest("prometheus.url must be an http(s) URL")
		}
		// Credentials must go through prometheusAuth (encrypted at rest, stripped from admin
		// reads) — config.* is returned to read-only admins, so plaintext side-doors are
		// rejected: no userinfo in the URL, no Authorization-class headers.
		if u, err := url.Parse(p.URL); err == nil && u.User != nil {
			return httpx.BadRequest("prometheus.url must not embed credentials — use prometheusAuth")
		}
		switch p.Schema {
		case "", metrics.PromSchemaLibvirtExporter:
		default:
			return httpx.BadRequest("prometheus.schema must be one of: libvirt-exporter")
		}
		if p.TimeoutSeconds < 0 {
			return httpx.BadRequest("prometheus.timeoutSeconds must be zero (default) or positive")
		}
		headers := pgdoc.M{}
		for k, v := range p.Headers {
			if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Proxy-Authorization") {
				return httpx.BadRequest("prometheus.headers must not carry Authorization — use prometheusAuth")
			}
			if k != "" && v != "" {
				headers[k] = v
			}
		}
		metricsCfg["prometheus"] = pgdoc.M{
			"url": p.URL, "schema": p.Schema, "headers": headers,
			"basicUser": p.BasicUser, "insecureTls": p.InsecureTLS,
			"caCert": p.CACert, "timeoutSeconds": p.TimeoutSeconds,
		}
	}
	if body.Source == externalservice.MetricsSourcePrometheus && storedPromURL(metricsCfg) == "" {
		return httpx.BadRequest("prometheus.url is required when source is prometheus (none stored)")
	}
	if body.PrometheusAuth != nil {
		secret := ensureMap(doc, "secret")
		setSecretLeaf(h, secret, "prometheusBasicPassword", body.PrometheusAuth.BasicPassword)
		setSecretLeaf(h, secret, "prometheusBearerToken", body.PrometheusAuth.BearerToken)
	}
	return nil
}

// storedPromURL reads metrics.prometheus.url out of the (merged) metrics config map
// (pgdoc.M is a map[string]any alias, so this covers fresh writes and stored docs alike).
func storedPromURL(metricsCfg pgdoc.M) string {
	if p, ok := metricsCfg["prometheus"].(map[string]any); ok {
		s, _ := p["url"].(string)
		return s
	}
	return ""
}

// platformOnlySecretErr refuses a provider secret that carries secret.functionWakeToken, at a create or an update of
// the provider API (operator input, and stage 10's body, which never has it). Only a platform run stores that token
// (PlatformFunctionWakeToken): it mints it once and replaces it on an apply started with rotateFunctionWakeToken.
// A token written by hand would let a proxy that holds it report and so open the functions gate on a sandbox chart
// that has no function objects. Any value is refused, blank too: there is nothing an operator may do with this key.
// The same holds for secret.functionPublicWakeToken, the public proxy's bearer, which only a platform run mints.
func platformOnlySecretErr(secret any) *httpx.HTTPError {
	if s, _ := secret.(map[string]any); s != nil {
		if _, ok := s["functionWakeToken"]; ok {
			return httpx.BadRequest("secret.functionWakeToken is stored only by a platform run, which mints it once; to replace it, start an apply with rotateFunctionWakeToken")
		}
		if _, ok := s["functionPublicWakeToken"]; ok {
			return httpx.BadRequest("secret.functionPublicWakeToken is stored only by a platform run, which mints it")
		}
	}
	return nil
}

// dropGatewayTokenID takes config.csiGatewayTokenId out of a body that does not carry its secret. The provider form
// sends back the id it read, so a page opened before a rotation of the token would put the old id beside the new
// secret. The two are one value: set together, or cleared with an empty id.
func dropGatewayTokenID(cfg map[string]any, secret any) {
	s, _ := secret.(map[string]any)
	if v, _ := s["csiGatewaySecret"].(string); v == "" && cfg["csiGatewayTokenId"] != "" {
		delete(cfg, "csiGatewayTokenId")
	}
}

// gatewayToken is the CSI gateway's token pair on a provider document, the secret as it is stored.
func gatewayToken(doc pgdoc.M) (pair [2]string) {
	cfg, _ := doc["config"].(map[string]any)
	secret, _ := doc["secret"].(map[string]any)
	pair[0], _ = cfg["csiGatewayTokenId"].(string)
	pair[1], _ = secret["csiGatewaySecret"].(string)
	return pair
}

// setSecretLeaf applies the blank-keeps / "-"-clears convention to one encrypted secret
// leaf: a non-blank value is encrypted and stored, blank leaves the stored value untouched,
// and the literal "-" removes it (so an operator can revoke a credential without pasting a
// replacement).
func setSecretLeaf(h *Handler, secret pgdoc.M, key, value string) {
	switch value {
	case "":
	case "-":
		delete(secret, key)
	default:
		if h.esSvc != nil {
			secret[key] = h.esSvc.EncryptSecret(value)
		} else {
			secret[key] = value
		}
	}
}

// serviceFieldSet is the shared body for every persisted field-set PUT (and the no-op /update):
// gate ADMIN_SERVICE_MANAGE → look up by id (404, exact "Service not found: %s") → apply the
// per-field mutation onto the stored doc → ReplaceDoc → return the shaped doc (shapeExternalService)
// with the secret stripped. The `apply` closure decodes the body and mutates the doc; a returned
// *HTTPError (e.g. a bad body) short-circuits before the find. This is a look-up → mutate → save.
func (h *Handler) serviceFieldSet(w http.ResponseWriter, r *http.Request, apply func(*http.Request, pgdoc.M) *httpx.HTTPError) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	id := chi.URLParam(r, "id")
	doc, err := h.repo.FindDoc(r.Context(), externalServiceCollection, id)
	if httpx.WriteError(w, err) {
		return
	}
	if doc == nil {
		httpx.WriteError(w, serviceNotFoundErr(id))
		return
	}
	connection, status := objectStoreConnection(doc), doc["status"]
	was := readOf(doc)
	wasFunctions, _ := functionsBlock(doc) // a struct: apply may change the doc's maps in place
	if aerr := apply(r, doc); aerr != nil {
		httpx.WriteError(w, aerr)
		return
	}
	answers := takeAnswers(doc)
	// Turning a service off must work with the store down; turning one on proves it, as its connection may predate the check.
	newConnection := objectStoreConnection(doc) != connection
	if newConnection || (doc["status"] != status && doc["status"] != externalservice.StatusDisabled) {
		if herr := h.checkObjectStoreRow(r.Context(), doc); herr != nil {
			httpx.WriteError(w, herr)
			return
		}
	}
	if newConnection {
		delete(doc, "provisionError") // it was about the old connection
	}
	// A sandbox provider stays or goes live only while its release gates hold.
	if herr := h.checkSandboxGoLive(r.Context(), doc); herr != nil {
		httpx.WriteError(w, herr)
		return
	}
	save := func(ctx context.Context) error {
		return h.writeProvider(ctx, id, doc, was, func(ctx context.Context) error {
			return h.repo.ReplaceDoc(ctx, externalServiceCollection, id, doc)
		})
	}
	if es := (&externalservice.ExternalService{Config: ensureConfig(doc)}); es.IsProxmox() && h.esSvc != nil {
		var herr *httpx.HTTPError
		if save, herr = h.changedProxmox(r.Context(), id, doc, answers, was, save); herr != nil {
			httpx.WriteError(w, herr)
			return
		}
	}
	if httpx.WriteError(w, save(r.Context())) {
		return
	}
	// A lower floor lets the reaper stop functions the old one held: their stops are dated from now, not before.
	if next, ok := functionsBlock(doc); ok && h.lowerFunctionFloors != nil {
		if err := h.lowerFunctionFloors(r.Context(), id, wasFunctions, next); err != nil {
			slog.Warn("sandbox provider: stamp the lowered floor of its functions", "service", id, "err", err)
		}
	}
	// What the save takes away of public endpoints (the block, a project off its list, the provider DISABLED) stops
	// now; a cluster that cannot be reached is left to the deploy sync of the next minute.
	if _, ok := functionsBlock(doc); ok && h.syncFunctionMarks != nil {
		if err := h.syncFunctionMarks(r.Context(), id); err != nil {
			slog.Warn("sandbox provider: the public marks of its functions", "service", id, "err", err)
		}
	}
	// TODO(audit): CONFIGURE/UPDATE PLATFORM audit event {setting:...}
	shapeExternalService(doc)
	httpx.OK(w, doc)
}

// runOwnedConfig are the keys of a provider's config that a platform run alone writes, for its autoscaled groups: the
// memory every placement keeps free, the requests of new control planes and how many sandbox machines there may be. The
// console sends a config block back as it read it, which may have been before the run. The same goes for the last two,
// written at a network apply and by the state sync after it: without them nobody looks for the tenants' path any more.
var runOwnedConfig = [][]string{{"reservedPlatformMemory"}, {"cluster", "controlPlaneRequests"}, {"sandbox", "maxMachines"}, {"networkApplied"}, {"tenantPath"}}

// filledConfig are the keys the API writes by itself into a provider that has none, once (externalservice.FillRegions and
// FillLocations).
var filledConfig = [][]string{{"region"}, {externalservice.ProxmoxServiceIDKey}, {"cluster", externalservice.ProxmoxServiceIDKey}, {"sandbox", externalservice.ProxmoxServiceIDKey}}

// providerRead is what a save found in the row it read, taken before the change is applied: a value that the change left
// alone gives way to the one the row has when it is written (writeProvider).
type providerRead struct {
	token     [2]string // gatewayToken
	filled    []string  // the values of filledConfig
	compute   string    // kamajiCompute
	endpoints []string  // of a Proxmox provider
}

func readOf(doc pgdoc.M) providerRead {
	cfg, _ := doc["config"].(map[string]any)
	was := providerRead{token: gatewayToken(doc), compute: kamajiCompute(cfg), endpoints: (&externalservice.ExternalService{Config: cfg}).PVEConfig().Endpoints()}
	for _, path := range filledConfig {
		block, _ := configBlock(cfg, path)
		was.filled = append(was.filled, str(block[path[len(path)-1]]))
	}
	return was
}

// configBlock is the map of cfg that holds the last key of path, which has one or two.
func configBlock(cfg map[string]any, path []string) (map[string]any, bool) {
	if len(path) == 1 {
		return cfg, cfg != nil
	}
	m, ok := cfg[path[0]].(map[string]any)
	return m, ok
}

// keepOmittedLocation puts the stored link to a Proxmox provider into a cluster or sandbox block of a body that does not
// name the key. The block replaces the stored one, and a page opened before the API wrote the link does not know it. An
// empty value takes the link away.
func keepOmittedLocation(c, stored map[string]any) {
	for _, path := range filledConfig {
		if len(path) == 1 {
			continue // merged by itself: a body without the key keeps it
		}
		from, _ := configBlock(stored, path)
		to, ok := configBlock(c, path)
		key := path[len(path)-1]
		if _, named := to[key]; ok && !named && from[key] != nil {
			to[key] = from[key]
		}
	}
}

// kindChangeErr refuses a save that turns a Proxmox provider into another kind or another kind into one: the rules
// between the clusters are checked when a Proxmox provider is added, and projects and resources are bound by kind.
func kindChangeErr(c, stored map[string]any) *httpx.HTTPError {
	next, sent := c["provider"]
	if !sent {
		return nil
	}
	is, _ := next.(string)
	if was, _ := stored["provider"].(string); is != was && (is == "proxmox" || was == "proxmox") {
		return httpx.BadRequest(fmt.Sprintf("config.provider cannot change from %q to %q: add a new provider", was, is))
	}
	return nil
}

// writeProvider runs write, the write of an operator's change of a provider, with the run's keys in doc as they are stored
// at that moment. The row is locked until then, so a run's own write (PlatformSandboxSite, PlatformRegister) comes before
// or after: doc was read earlier, with live checks in between, and would take back what a run wrote since. The same holds
// for the CSI gateway's token, which may have been minted or replaced meanwhile (csigw.Tokens.Ensure): the pair the row
// holds now goes into doc too, unless this change is about it (was is the row as this change read it). And for the keys
// the API fills in by itself (filledConfig). A Proxmox provider that this change gives a Kubernetes provider is checked here,
// where nobody can delete it before the write; a change of the provider's Proxmox API address that says nothing about it has
// it decided again here, by the address the row holds now (movedKamajiCompute). write stores doc, as a whole or in part.
func (h *Handler) writeProvider(ctx context.Context, id string, doc pgdoc.M, was providerRead, write func(ctx context.Context) error) error {
	cfg := ensureConfig(doc)
	run := h.repo.db.WithTx
	if cfg["provider"] == "kamaji" {
		run = h.compared
	}
	return run(ctx, func(ctx context.Context) error {
		var now pgdoc.M
		found, err := h.repo.c(externalServiceCollection).GetForUpdate(ctx, id, &now)
		if err != nil {
			return err
		}
		if !found {
			return serviceNotFoundErr(id)
		}
		stored, _ := now["config"].(map[string]any)
		chosen := kamajiCompute(cfg) != was.compute
		keepRunOwned(stored, cfg)
		keepFilled(stored, cfg, was.filled)
		if chosen {
			if err := h.kamajiComputeErr(ctx, cfg); err != nil {
				return err
			}
		} else if err := h.moveKamajiCompute(ctx, id, str(doc["name"]), stored, cfg); err != nil {
			return err
		}
		if pair := gatewayToken(now); gatewayToken(doc) == was.token && pair != gatewayToken(doc) {
			for i, at := range []struct{ block, key string }{{"config", "csiGatewayTokenId"}, {"secret", "csiGatewaySecret"}} {
				if m := ensureMap(doc, at.block); pair[i] == "" {
					delete(m, at.key)
				} else {
					m[at.key] = pair[i]
				}
			}
		}
		return write(ctx)
	})
}

// moveKamajiCompute writes what movedKamajiCompute answers into cfg, about to replace stored, with its audit event.
func (h *Handler) moveKamajiCompute(ctx context.Context, id, name string, stored, cfg map[string]any) error {
	block, ok := cfg["cluster"].(map[string]any)
	if !ok {
		return nil
	}
	at, moved, err := h.movedKamajiCompute(ctx, stored, cfg)
	was := kamajiCompute(stored)
	if err != nil || !moved || at == was {
		return err
	}
	block[externalservice.ProxmoxServiceIDKey] = at
	if h.audit == nil {
		return nil
	}
	return h.audit.Log(ctx, externalservice.Filled{ServiceID: id, Name: name, Field: "config.cluster." + externalservice.ProxmoxServiceIDKey, Value: at, Was: was}.AuditEvent())
}

// keepFilled gives cfg the filledConfig keys of stored, but for those the change set: was are the values it read. No value
// and an empty one are the same.
func keepFilled(stored, cfg map[string]any, was []string) {
	for i, path := range filledConfig {
		from, _ := configBlock(stored, path)
		to, ok := configBlock(cfg, path)
		key := path[len(path)-1]
		if !ok || str(to[key]) != was[i] {
			continue
		}
		if v, has := from[key]; has {
			to[key] = v
		} else {
			delete(to, key)
		}
	}
}

// keepRunOwned gives cfg the runOwnedConfig keys of stored, and takes away those that stored does not have.
func keepRunOwned(stored, cfg map[string]any) {
	for _, path := range runOwnedConfig {
		from, to, key := stored, cfg, path[len(path)-1]
		if len(path) == 2 {
			from, _ = stored[path[0]].(map[string]any)
			block, ok := cfg[path[0]].(map[string]any)
			if !ok {
				continue // the save took the block away, or it never had one
			}
			to = block
		}
		if v, ok := from[key]; ok {
			to[key] = v
		} else {
			delete(to, key)
		}
	}
}

// ensureConfig returns the doc's `config` sub-map, creating an empty one when absent or non-map
// (the stored config is always present in the practical post-create state, but we create-on-write
// to stay nil-safe).
func ensureConfig(doc pgdoc.M) pgdoc.M {
	return ensureMap(doc, "config")
}

// ensureMap returns parent[key] as a pgdoc.M, creating (and storing) an empty one when absent or not
// already a map. Handles both pgdoc.M and map[string]any (the latter from a freshly-decoded body).
func ensureMap(parent pgdoc.M, key string) pgdoc.M {
	switch m := parent[key].(type) {
	case map[string]any:
		converted := pgdoc.M(m)
		parent[key] = converted
		return converted
	default:
		m2 := pgdoc.M{}
		parent[key] = m2
		return m2
	}
}
