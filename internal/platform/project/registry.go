package project

// registry.go — what a project has in the platform's container registry:
//
//	GET    /api/v1/project/{id}/registry                          host, state, usage and quota
//	GET    /api/v1/project/{id}/registry/repositories             the names of its repositories, in pages
//	GET    /api/v1/project/{id}/registry/tags?repository=         the tags of one, and which functions need them
//	DELETE /api/v1/project/{id}/registry/tags?repository=&tag=    one tag, and the image when no other tag names it
//
// and what the platform does with it: the measured usage that the page and the bill read (SyncRegistryUsage), and the
// registry's part of a project's deletion (teardownRegistry). The portal reads and deletes over the registry's public
// host, with a pass that it signs itself. The tokens and the token service are registry_tokens.go.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/registry"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/paging"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const (
	registryReadTimeout   = 30 * time.Second
	registryPingTimeout   = 3 * time.Second
	registryDeleteTimeout = time.Minute // it keeps one of the process's few lock connections
	registryLockWait      = 15 * time.Second
	registryAtOnce        = 8   // requests of one call that are open to the registry
	registryMaxParts      = 100 // images below one index that are read, at any depth
	// registryDrain is how long after a project left ENABLED a push can still end: a pass from just before holds that long,
	// and the minute is for the clocks and for a manifest on its way.
	registryDrain = registry.PassLifetime + time.Minute
)

// registryHTTP reaches the registries. A pass is not carried along a redirect: the registry has none.
var registryHTTP = &http.Client{Timeout: registryReadTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// SetRegistryHTTPForTest replaces the client the registry is reached with.
func (h *Handler) SetRegistryHTTPForTest(c *http.Client) { h.regHTTP = c }

// registryAccess is what a pass of the portal names. An empty repository is the list of all of them.
func registryAccess(repository string, actions ...string) registry.Access {
	return registry.Access{Type: "repository", Name: repository, Actions: actions}
}

// registryClient is the registry of es, with a pass of the portal's own for access. It holds for registry.PassLifetime.
func (h *Handler) registryClient(es *externalservice.ExternalService, access ...registry.Access) (*ociRegistry, externalservice.RegistryConfig, error) {
	cfg, err := es.RegistryConfig()
	if err != nil {
		return nil, cfg, fmt.Errorf("provider %s: %w", es.ID, err)
	}
	pass, _, err := registry.Sign(cfg.SigningKey, registry.Claims{Subject: registry.KindPortal, Audience: cfg.Host, Access: access,
		Portal: registry.PortalClaim{Kind: registry.KindPortal}}, time.Now(), nil)
	c := registryHTTP
	if h.regHTTP != nil {
		c = h.regHTTP
	}
	return &ociRegistry{base: "https://" + cfg.Host, pass: pass, http: c}, cfg, err
}

// registryOf is the container registry the project is attached to, one that is not disabled first. nil: it has none.
func (h *Handler) registryOf(ctx context.Context, p *Project) (*externalservice.ExternalService, error) {
	var disabled *externalservice.ExternalService
	for _, id := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, id)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if es.IsRegistry() {
			if !es.IsDisabled() {
				return es, nil
			}
			disabled = es
		}
	}
	return disabled, nil
}

// registryDown is the answer when the registry fails. What it said goes to the log.
func registryDown(cause error) error {
	return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "The container registry does not answer. Try again later").WithCause(cause)
}

var (
	errNoRegistry   = httpx.NotFound("This project has no container registry")
	errNoRepository = httpx.NotFound("Repository not found")
	errNoTag        = httpx.NotFound("Tag not found")
)

func (h *Handler) projectRegistry(w http.ResponseWriter, r *http.Request, perm string) (*user.User, *Project, *externalservice.ExternalService, bool) {
	u, ok := h.principal(w, r)
	if !ok {
		return nil, nil, nil, false
	}
	p, ok := h.project(w, r, u, perm)
	if !ok {
		return nil, nil, nil, false
	}
	es, err := h.registryOf(r.Context(), p)
	if err == nil && es == nil {
		err = errNoRegistry
	}
	if err != nil {
		h.fail(w, err)
		return nil, nil, nil, false
	}
	return u, p, es, true
}

// ---- usage -------------------------------------------------------------------------------------

// registryUsedBytes is what a REGISTRY row holds: what the project had stored when it was last measured.
func registryUsedBytes(row *cloud.CloudResource) int64 {
	n, _ := row.Data["usedBytes"].(float64) // a row read from the database: its numbers are JSON's
	return int64(n)
}

// registryGet: a project that has stored nothing yet has no row, and nothing used.
func (h *Handler) registryGet(w http.ResponseWriter, r *http.Request) {
	_, p, es, ok := h.projectRegistry(w, r, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	ctx := r.Context()
	reg, cfg, err := h.registryClient(es)
	if err != nil {
		h.fail(w, err)
		return
	}
	row, err := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, p.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	view := struct {
		Host       string `json:"host"`
		Prefix     string `json:"prefix"`
		State      string `json:"state"`
		UsedBytes  int64  `json:"usedBytes"`
		MeasuredAt any    `json:"measuredAt,omitempty"`
		QuotaGiB   int64  `json:"quotaGiB"`
	}{Host: cfg.Host, Prefix: p.ID, State: "READY", QuotaGiB: cfg.QuotaBytes >> 30}
	if row != nil {
		view.UsedBytes, view.MeasuredAt = registryUsedBytes(row), row.Data["measuredAt"]
	}
	ping, cancel := context.WithTimeout(ctx, registryPingTimeout)
	defer cancel()
	if _, err := reg.head(ping, http.MethodGet, "/v2/"); err != nil {
		slog.Warn("container registry does not answer", "serviceId", es.ID, "err", err)
		view.State = "UNAVAILABLE"
	}
	httpx.OK(w, view)
}

// SyncRegistryUsage reads from each container registry what every project has stored there into the projects' REGISTRY
// rows (scheduled every 5 minutes, as often as the registry measures itself). A read that fails changes nothing: the page
// and the bill go on with the last value. The same run finishes the deletes that the registry failed on (registryCleanup).
func (h *Handler) SyncRegistryUsage(ctx context.Context) {
	services, err := h.esSvc.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		slog.Error("registry usage: list providers", "err", err)
		return
	}
	for i := range services {
		if es := &services[i]; es.IsRegistry() { // a disabled one too: what is stored stays stored
			if err := h.syncRegistryUsage(ctx, es); err != nil {
				slog.Error("registry usage: the last values stay", "serviceId", es.ID, "err", err)
			}
			if err := h.finishRegistryCleanups(ctx, es); err != nil {
				slog.Error("container registry: images whose last tag was deleted are left for the next run", "serviceId", es.ID, "err", err)
			}
		}
	}
}

func (h *Handler) syncRegistryUsage(ctx context.Context, es *externalservice.ExternalService) error {
	reg, _, err := h.registryClient(es)
	if err != nil {
		return err
	}
	var usage struct {
		MeasuredAt time.Time        `json:"measuredAt"`
		Projects   map[string]int64 `json:"projects"`
	}
	if _, err := reg.getJSON(ctx, "/usage", "", &usage); err != nil {
		return err
	}
	if usage.MeasuredAt.IsZero() || usage.Projects == nil {
		return errors.New("the registry's answer is no usage")
	}
	data := func(projectID string, before map[string]any) map[string]any {
		used := usage.Projects[projectID]
		return map[string]any{"name": "Container registry", "usedBytes": used, "measuredAt": usage.MeasuredAt.UTC().Format(time.RFC3339),
			"sizes": billingresource.RegistrySizes(before["sizes"], used, usage.MeasuredAt)}
	}
	rows, err := h.cloud.FindByServiceAndType(ctx, es.ID, cloud.TypeRegistry)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var errs []error
	known := map[string]bool{}
	for i := range rows { // a project that the answer leaves out has nothing stored any more
		row := &rows[i]
		known[row.ProjectID] = true
		row.Data, row.UpdatedAt = data(row.ProjectID, row.Data), &now
		if _, err := h.cloud.Update(ctx, row); err != nil {
			errs = append(errs, err)
		}
	}
	for id, bytes := range usage.Projects {
		if !known[id] && bytes > 0 {
			errs = append(errs, h.newRegistryRow(ctx, es, id, data(id, nil), now))
		}
	}
	return errors.Join(errs...)
}

// newRegistryRow begins a project's row, and with it its bill, with the first bytes it has stored. The project is read
// under its row lock: once its deletion has begun nothing comes back for a new row.
func (h *Handler) newRegistryRow(ctx context.Context, es *externalservice.ExternalService, projectID string, data map[string]any, now time.Time) error {
	db := h.cloud.DB()
	return db.WithTx(ctx, func(ctx context.Context) error {
		var p Project
		found, err := db.C("project").GetForUpdate(ctx, projectID, &p)
		if err != nil || !found || !p.HasService(es.ID) || p.Status == StatusDeleteInProgress || p.Status == StatusDeleted {
			return err
		}
		_, err = h.cloud.InsertIfAbsent(ctx, &cloud.CloudResource{ProjectID: projectID, ServiceID: es.ID, Region: es.CephRegion(),
			Type: cloud.TypeRegistry, ExternalID: projectID, Data: data, CreatedAt: &now, UpdatedAt: &now})
		return err
	})
}

// ---- repositories and tags ---------------------------------------------------------------------

// registryRepositories lists the names without the project's part, sorted; ?after= is the last name of the page before.
//
// ponytail: every page reads the list of the whole registry (the registry walks its directories, 1000 names a request).
// Keep the names for some seconds once a site has many thousands of repositories.
func (h *Handler) registryRepositories(w http.ResponseWriter, r *http.Request) {
	_, p, es, ok := h.projectRegistry(w, r, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	page, ok := paging.FromRequest(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), registryReadTimeout)
	defer cancel()
	names, err := h.projectRepositories(ctx, es, p.ID)
	if err != nil {
		h.fail(w, registryDown(err))
		return
	}
	total, offset := int64(len(names)), int64(0)
	rest := []string{} // an empty list, not null
	for _, name := range names {
		if name = strings.TrimPrefix(name, p.ID+"/"); name > page.After {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	out := httpx.Paging{Limit: &page.Limit, Offset: &offset, Total: &total}
	if len(rest) > page.Limit {
		rest = rest[:page.Limit]
		out.NextMarker = &rest[page.Limit-1]
	}
	httpx.Page(w, rest, out)
}

// projectRepositories are the project's repositories with their full names.
func (h *Handler) projectRepositories(ctx context.Context, es *externalservice.ExternalService, projectID string) ([]string, error) {
	reg, _, err := h.registryClient(es, registryAccess("", "pull"))
	if err != nil {
		return nil, err
	}
	return reg.repos(ctx, projectID+"/")
}

type registryTag struct{ name, digest string }

// tagged reads which digest each tag of a repository names. A tag that goes meanwhile is left out.
func (o *ociRegistry) tagged(ctx context.Context, repo string) ([]registryTag, error) {
	var list struct {
		Tags []string `json:"tags"`
	}
	if _, err := o.getJSON(ctx, "/v2/"+repo+"/tags/list", "", &list); err != nil {
		return nil, err
	}
	digests := make([]string, len(list.Tags))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(registryAtOnce)
	for i, tag := range list.Tags {
		if !registry.ValidTag(tag) {
			continue
		}
		g.Go(func() error {
			hdr, err := o.head(gctx, http.MethodHead, "/v2/"+repo+"/manifests/"+tag)
			if isOCIStatus(err, http.StatusNotFound) {
				return nil
			}
			if err == nil && !registryDigestRe.MatchString(hdr.Get("Docker-Content-Digest")) {
				err = fmt.Errorf("registry: no digest for %s:%s", repo, tag)
			}
			digests[i] = hdr.Get("Docker-Content-Digest")
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := make([]registryTag, 0, len(list.Tags))
	for i, tag := range list.Tags {
		if digests[i] != "" {
			out = append(out, registryTag{tag, digests[i]})
		}
	}
	return out, nil
}

// registryDigestRe is a digest that can stand in a path: what an image index names comes from whoever pushed it.
var registryDigestRe = regexp.MustCompile(`^[a-z0-9]+:[0-9a-f]{32,128}$`)

// registryImage is what an image's manifest says.
type registryImage struct {
	digests []string   // its own and those of the images below an index, at any depth, each before what is below it
	partial bool       // there are more below than registryMaxParts: digests does not hold them all
	size    *int64     // configuration and layers, a layer that several platforms share once; nil: not known
	created *time.Time // the date in the image; nil: none
}

// registryImages keeps what was read of an image by its digest, whose content never changes.
type registryImages struct {
	mu sync.Mutex
	m  map[string]registryImage
}

const registryImagesMax = 10000

func (c *registryImages) get(digest string) (registryImage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	im, ok := c.m[digest]
	return im, ok
}

func (c *registryImages) put(digest string, im registryImage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= registryImagesMax {
		c.m = map[string]registryImage{}
	}
	c.m[digest] = im
}

type ociDescriptor struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type ociManifest struct {
	Config    ociDescriptor   `json:"config"`
	Layers    []ociDescriptor `json:"layers"`
	Manifests []ociDescriptor `json:"manifests"` // of an index
}

// registryImage reads an image, with everything below an index. Its date is that of the first platform. A part that is
// missing (an index may name images that were never pushed) leaves the size out.
func (h *Handler) registryImage(ctx context.Context, reg *ociRegistry, repo, digest string) (registryImage, error) {
	if im, ok := h.regImages.get(digest); ok {
		return im, nil
	}
	var im registryImage
	var images []ociManifest
	whole, seen := true, map[string]bool{digest: true}
	var read func(string) error
	read = func(d string) error {
		var m ociManifest
		_, err := reg.getJSON(ctx, "/v2/"+repo+"/manifests/"+d, manifestAccept, &m)
		if d != digest && isOCIStatus(err, http.StatusNotFound) {
			whole, err = false, nil
		}
		if err != nil {
			return err
		}
		images = append(images, m)
		for _, part := range m.Manifests {
			switch {
			case seen[part.Digest]:
			case !registryDigestRe.MatchString(part.Digest):
				whole = false
			case len(seen) > registryMaxParts:
				whole, im.partial = false, true
			default:
				seen[part.Digest] = true
				if err := read(part.Digest); err != nil {
					return err
				}
			}
		}
		im.digests = append(im.digests, d) // behind all that is below it
		return nil
	}
	if err := read(digest); err != nil {
		return registryImage{}, err
	}
	slices.Reverse(im.digests)
	blobs, size := map[string]bool{}, int64(0)
	for _, m := range images {
		for _, d := range append(m.Layers, m.Config) {
			if d.Digest == "" || blobs[d.Digest] {
				continue
			}
			blobs[d.Digest] = true
			size += max(d.Size, 0)
		}
	}
	if whole && size >= 0 {
		im.size = &size
	}
	for _, m := range images {
		if !registryDigestRe.MatchString(m.Config.Digest) {
			continue
		}
		var config struct {
			Created *time.Time `json:"created"`
		}
		if _, err := reg.getJSON(ctx, "/v2/"+repo+"/blobs/"+m.Config.Digest, "", &config); err != nil {
			slog.Debug("container registry: read an image's configuration", "repository", repo, "err", err)
			whole = false // not kept: it may be read the next time
		} else if config.Created != nil && !config.Created.IsZero() {
			im.created = config.Created
		}
		break
	}
	if whole {
		h.regImages.put(digest, im)
	}
	return im, nil
}

// registryNeed is an image of the project's registry that a deployment of a function needs: by its tag, or by a digest
// (then tag is "").
type registryNeed struct{ repository, tag, digest, function string }

// of reports that the need is for this tag, or for the image it names or a part of it (a rollback names one platform's).
func (n registryNeed) of(repository string, tag registryTag, im registryImage) bool {
	if n.repository != repository {
		return false
	}
	return n.tag != "" && n.tag == tag.name || n.digest != "" && (n.digest == tag.digest || slices.Contains(im.digests, n.digest))
}

// registryNeeds are the images that the project's functions need: what serves or is being rolled out is pulled at every
// start by the reference it was deployed with, and each deployment that served can be rolled back to (rollbackImage).
func (h *Handler) registryNeeds(ctx context.Context, host, projectID string) ([]registryNeed, error) {
	if h.fns == nil || h.fnDeps == nil {
		return nil, nil
	}
	var fns []functionDoc
	var deps []functionDeployment
	if err := h.fns.Find(ctx, pgdoc.M{"projectId": projectID}, &fns); err != nil {
		return nil, err
	}
	if err := h.fnDeps.Find(ctx, pgdoc.M{"projectId": projectID, "state": pgdoc.M{"$ne": depFailed}}, &deps); err != nil {
		return nil, err
	}
	names := map[string]string{}
	for i := range fns {
		names[fns[i].ID] = fns[i].Name
	}
	var out []registryNeed
	for i := range deps {
		images := []string{rollbackImage(&deps[i])}
		if deps[i].State != depSuperseded {
			images = append(images, deps[i].Image)
		}
		for _, image := range images {
			n, ok := registryReference(host, image)
			if n.function = names[deps[i].FunctionID]; ok && n.function != "" {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// registryReference reads an image reference in the registry of this host, with or without the port of HTTPS. A digest
// decides, whatever tag stands beside it.
func registryReference(host, image string) (n registryNeed, ok bool) {
	server, rest, _ := strings.Cut(image, "/")
	if !strings.EqualFold(strings.TrimSuffix(server, ":443"), strings.TrimSuffix(host, ":443")) {
		return n, false
	}
	n.repository, n.digest, _ = strings.Cut(rest, "@")
	n.repository, n.tag, _ = strings.Cut(n.repository, ":")
	switch {
	case n.digest != "":
		n.tag = ""
	case n.tag == "":
		n.tag = "latest"
	}
	return n, n.repository != ""
}

// registryTags: a tag's size and date come from the image; usedBy names the functions that need it.
func (h *Handler) registryTags(w http.ResponseWriter, r *http.Request) {
	_, p, es, ok := h.projectRegistry(w, r, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	repo := p.ID + "/" + r.URL.Query().Get("repository")
	if !registry.InProject(p.ID, repo) {
		h.fail(w, errNoRepository)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), registryReadTimeout)
	defer cancel()
	reg, cfg, err := h.registryClient(es, registryAccess(repo, "pull"))
	if err != nil {
		h.fail(w, err)
		return
	}
	needs, err := h.registryNeeds(ctx, cfg.Host, p.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	type view struct {
		Name      string     `json:"name"`
		Digest    string     `json:"digest"`
		SizeBytes *int64     `json:"sizeBytes"`
		CreatedAt *time.Time `json:"createdAt"`
		UsedBy    []string   `json:"usedBy,omitempty"`
	}
	tags, err := reg.tagged(ctx, repo)
	if isOCIStatus(err, http.StatusNotFound) {
		h.fail(w, errNoRepository)
		return
	}
	out := make([]view, len(tags))
	if err == nil {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(registryAtOnce)
		for i, tag := range tags {
			g.Go(func() error {
				im, err := h.registryImage(gctx, reg, repo, tag.digest)
				if err != nil && !isOCIStatus(err, http.StatusNotFound) {
					return err
				}
				v := view{Name: tag.name, Digest: tag.digest, SizeBytes: im.size, CreatedAt: im.created}
				for _, n := range needs {
					if n.of(repo, tag, im) {
						v.UsedBy = append(v.UsedBy, n.function)
					}
				}
				slices.Sort(v.UsedBy)
				v.UsedBy = slices.Compact(v.UsedBy)
				out[i] = v
				return nil
			})
		}
		err = g.Wait()
	}
	if err != nil {
		h.fail(w, registryDown(err))
		return
	}
	httpx.OK(w, out)
}

// ---- delete ------------------------------------------------------------------------------------

// withRegistryLock runs fn while nothing else of the portal deletes in the project's registry. Whatever gives an image a
// tag to keep it has to hold it too: a delete looks which tags name an image, and then deletes the image. It asks again
// and again in place of waiting in the database, where each one that waits holds a connection.
func (h *Handler) withRegistryLock(ctx context.Context, projectID string, fn func() error) error {
	for end := time.Now().Add(registryLockWait); ; {
		got, err := h.cloud.DB().WithAdvisoryLock(ctx, "registry:"+projectID, true, fn)
		if got || err != nil {
			return err
		}
		if time.Now().After(end) {
			return conflict("Another change of this project's registry is running. Try again")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// registryTagDelete deletes a tag, and the image when no other tag names it: else the image would fill the quota until the
// registry's clean-up takes images without a tag. cleanupPending: the registry failed on the way, and the image, or a part
// of it, is left to the next run of the usage job.
func (h *Handler) registryTagDelete(w http.ResponseWriter, r *http.Request) {
	u, p, es, ok := h.projectRegistry(w, r, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	name, tag := r.URL.Query().Get("repository"), r.URL.Query().Get("tag")
	repo := p.ID + "/" + name
	switch {
	case !registry.InProject(p.ID, repo):
		h.fail(w, errNoRepository)
		return
	case !registry.ValidTag(tag):
		h.fail(w, errNoTag)
		return
	case strings.HasPrefix(name+"/", registry.FunctionsPath):
		h.fail(w, httpx.Forbidden("Images in "+registry.FunctionsPath+" are the platform's: its builds write them, and they cannot be deleted here"))
		return
	case strings.HasPrefix(tag, registry.PinPrefix):
		h.fail(w, httpx.Forbidden("Tags that begin with "+registry.PinPrefix+" are the platform's: they keep the images of deployments"))
		return
	}
	// Not the client's to abandon between the tag and the image.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), registryDeleteTimeout)
	defer cancel()
	var digest string
	var out struct {
		ImageDeleted   bool `json:"imageDeleted"`
		CleanupPending bool `json:"cleanupPending"`
	}
	if err := h.withRegistryLock(ctx, p.ID, func() (err error) {
		digest, out.ImageDeleted, out.CleanupPending, err = h.deleteRegistryTag(ctx, es, p.ID, repo, tag)
		return err
	}); err != nil {
		h.fail(w, err)
		return
	}
	ev := registryAudit(u, p, audit.ActionDelete)
	ev.ResourceMetadata = map[string]any{"field": "registryTag", "repository": name, "tag": tag, "digest": digest,
		"imageDeleted": out.ImageDeleted, "cleanupPending": out.CleanupPending}
	h.audit.LogAsync(ev)
	httpx.OK(w, out)
}

// deleteRegistryTag runs under the registry lock. An image that a function needs keeps its tags: another tag that names it
// too would not hold it, as the next push can move that one.
func (h *Handler) deleteRegistryTag(ctx context.Context, es *externalservice.ExternalService, projectID, repo, name string) (digest string, imageDeleted, pending bool, err error) {
	reg, cfg, err := h.registryClient(es, registryAccess(repo, "pull", "delete"))
	if err != nil {
		return "", false, false, err
	}
	tags, err := reg.tagged(ctx, repo)
	if isOCIStatus(err, http.StatusNotFound) {
		return "", false, false, errNoRepository
	}
	if err != nil {
		return "", false, false, registryDown(err)
	}
	i := slices.IndexFunc(tags, func(t registryTag) bool { return t.name == name })
	if i < 0 {
		return "", false, false, errNoTag
	}
	tag := tags[i]
	needs, err := h.registryNeeds(ctx, cfg.Host, projectID)
	if err != nil {
		return "", false, false, err
	}
	im, err := h.registryImage(ctx, reg, repo, tag.digest)
	if err != nil {
		return "", false, false, registryDown(err)
	}
	for _, n := range needs {
		if n.of(repo, tag, im) {
			return "", false, false, conflict("Function " + n.function +
				" needs this image: it runs it, or can be rolled back to it. Nothing was deleted")
		}
		if im.partial && n.repository == repo && n.digest != "" {
			return "", false, false, conflict(fmt.Sprintf(
				"This image holds more than %d others, too many to look for the one that function %s needs. Nothing was deleted", registryMaxParts, n.function))
		}
	}
	c := registryCleanup{ID: es.ID + "/" + repo + "@" + tag.digest, ProjectID: projectID, ServiceID: es.ID, Repository: repo, Digests: im.digests, CreatedAt: time.Now().UTC()}
	if err := h.registryCleanups().Upsert(ctx, c.ID, c); err != nil {
		return "", false, false, err
	}
	if err := reg.remove(ctx, repo, tag.name); err != nil {
		// The record stays: the tag may be gone although the answer was lost. The next run finds the tag and forgets the
		// record. If a push has moved the tag to another image by then, the run deletes this one, as was asked.
		return "", false, false, registryDown(err)
	}
	// The tag is gone, so from here on it is a success.
	imageDeleted, err = h.cleanRegistryImage(ctx, reg, cfg.Host, &c)
	if err != nil {
		slog.Warn("container registry: the tag is deleted, its image is left to the next run", "repository", repo, "digest", tag.digest, "err", err)
	}
	return tag.digest, imageDeleted, err != nil, nil
}

// registryCleanup is an image to delete because its last tag went. It is written before the tag goes: without a tag nothing
// in the registry tells which image that was.
type registryCleanup struct {
	ID         string    `json:"id"` // <provider>/<repository>@<digest>
	ProjectID  string    `json:"projectId"`
	ServiceID  string    `json:"serviceId"`
	Repository string    `json:"repository"`
	Digests    []string  `json:"digests"` // registryImage.digests
	CreatedAt  time.Time `json:"createdAt"`
}

func (h *Handler) registryCleanups() *pgdoc.Store { return h.cloud.DB().C("registry_cleanups") }

// cleanRegistryImage runs under the registry lock. It deletes the image with its parts, unless a tag names it again or a
// function has come to need it, and forgets c. The parts go too: once the index is gone nothing names them, and their layers
// would fill the quota until the registry's clean-up takes images without a tag.
func (h *Handler) cleanRegistryImage(ctx context.Context, reg *ociRegistry, host string, c *registryCleanup) (deleted bool, err error) {
	tags, err := reg.tagged(ctx, c.Repository)
	if err != nil && !isOCIStatus(err, http.StatusNotFound) {
		return false, err
	}
	needs, err := h.registryNeeds(ctx, host, c.ProjectID)
	if err != nil {
		return false, err
	}
	named := func(digest string) bool {
		return slices.ContainsFunc(tags, func(t registryTag) bool { return t.digest == digest })
	}
	if !named(c.Digests[0]) && !slices.ContainsFunc(needs, func(n registryNeed) bool {
		return n.repository == c.Repository && slices.Contains(c.Digests, n.digest)
	}) {
		for i, digest := range c.Digests {
			if named(digest) {
				continue
			}
			gone, err := reg.removeImage(ctx, c.Repository, digest)
			if err != nil {
				return deleted, err
			}
			deleted = deleted || i == 0 && gone
		}
	}
	_, err = h.registryCleanups().DeleteByID(ctx, c.ID)
	return deleted, err
}

// removeImage deletes an image by its digest. One that is a part of another image stays: the registry refuses it.
func (o *ociRegistry) removeImage(ctx context.Context, repo, digest string) (gone bool, err error) {
	err = o.remove(ctx, repo, digest)
	if isOCIStatus(err, http.StatusMethodNotAllowed) {
		return false, nil
	}
	return err == nil, err
}

// finishRegistryCleanups goes on with the deletes that failed on this registry.
func (h *Handler) finishRegistryCleanups(ctx context.Context, es *externalservice.ExternalService) error {
	ctx, cancel := context.WithTimeout(ctx, registryDeleteTimeout)
	defer cancel()
	var left []registryCleanup
	if err := h.registryCleanups().Find(ctx, pgdoc.M{"serviceId": es.ID}, &left); err != nil {
		return err
	}
	var errs []error
	for i := range left {
		reg, cfg, err := h.registryClient(es, registryAccess(left[i].Repository, "pull", "delete"))
		if err != nil {
			return err
		}
		errs = append(errs, h.withRegistryLock(ctx, left[i].ProjectID, func() error {
			var c registryCleanup // the delete that wrote it may have ended meanwhile
			found, err := h.registryCleanups().Get(ctx, left[i].ID, &c)
			if err == nil && found {
				_, err = h.cleanRegistryImage(ctx, reg, cfg.Host, &c)
			}
			return err
		}))
	}
	return errors.Join(errs...)
}

// errRegistryDraining keeps a project in deletion until no push from before can end any more.
var errRegistryDraining = errors.New("a push from before the deletion may still end: its images are looked for once more")

// teardownRegistry ends what a project that is being deleted has in the container registries: the tokens first, then every
// image, then the rows that bill them. It can be repeated. No login of the project gets a pass any more, and none can be
// made (newRegistryToken), but one from before may still push: the project is forgotten only after a sweep that began when
// the last such pass was over, as nothing would ever look for a tag that came later.
func (h *Handler) teardownRegistry(ctx context.Context, p *Project, rows []cloud.CloudResource) error {
	draining := p.BillingStoppedAt != nil && time.Since(*p.BillingStoppedAt) < registryDrain
	if h.regTokens != nil {
		if _, err := h.regTokens.DeleteMany(ctx, pgdoc.M{"projectId": p.ID}); err != nil {
			return fmt.Errorf("tokens: %w", err)
		}
	}
	attached := false
	for _, id := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, id)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if !es.IsRegistry() {
			continue
		}
		attached = true
		repos, err := h.projectRepositories(ctx, es, p.ID)
		if err != nil {
			return err
		}
		for _, repo := range repos {
			if err := h.emptyRepository(ctx, es, repo); err != nil {
				return err
			}
		}
		var left []registryCleanup // images that lost their tag already, so the lists above do not name them
		if err := h.registryCleanups().Find(ctx, pgdoc.M{"projectId": p.ID, "serviceId": es.ID}, &left); err != nil {
			return err
		}
		for _, c := range left {
			reg, _, err := h.registryClient(es, registryAccess(c.Repository, "delete"))
			if err != nil {
				return err
			}
			for _, digest := range c.Digests {
				if _, err := reg.removeImage(ctx, c.Repository, digest); err != nil {
					return err
				}
			}
		}
	}
	if attached && draining {
		return errRegistryDraining
	}
	if _, err := h.registryCleanups().DeleteMany(ctx, pgdoc.M{"projectId": p.ID}); err != nil {
		return err
	}
	now := time.Now().UTC()
	for i := range rows {
		if err := h.cloud.DeleteAndArchive(ctx, &rows[i], now); err != nil {
			return err
		}
	}
	return nil
}

// emptyRepository deletes every tag, and then the images with their parts: without the second step their space comes back
// days later.
func (h *Handler) emptyRepository(ctx context.Context, es *externalservice.ExternalService, repo string) error {
	reg, _, err := h.registryClient(es, registryAccess(repo, "pull", "delete"))
	if err != nil {
		return err
	}
	tags, err := reg.tagged(ctx, repo)
	if isOCIStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var digests []string
	for _, t := range tags {
		im, err := h.registryImage(ctx, reg, repo, t.digest)
		if err != nil {
			slog.Warn("teardown: what is inside an image is left to the registry's clean-up", "repository", repo, "digest", t.digest, "err", err)
			im.digests = []string{t.digest}
		}
		digests = append(digests, im.digests...)
	}
	for _, t := range tags {
		if err := reg.remove(ctx, repo, t.name); err != nil {
			return err
		}
	}
	for _, digest := range digests {
		if _, err := reg.removeImage(ctx, repo, digest); err != nil {
			slog.Warn("teardown: an image without a tag is left to the registry's clean-up", "repository", repo, "digest", digest, "err", err)
		}
	}
	return nil
}
