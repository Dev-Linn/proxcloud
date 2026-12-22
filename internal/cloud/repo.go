package cloud

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/paging"
)

// Repo is the `cloudResource` persistence + sync layer (+ the `cloudResourceHistory`
// archive). The count reads back the project endpoints; the transactional locked
// upsert/OCC-update + archive + recreation guard back the sync job.
type Repo struct {
	db        *pgdoc.DB
	resources *pgdoc.Store
	history   *pgdoc.Store
	meter     *pgdoc.Store
	tasks     *pgdoc.Store
	ensured   atomic.Bool // resources and history exist: set by the first ensure that worked
}

func NewRepo(db *pgdoc.DB) *Repo {
	return &Repo{
		db:        db,
		resources: db.C("cloudResource"),
		history:   db.C("cloudResourceHistory"),
		meter:     db.C("meterState"),
		tasks:     db.C("vmTaskEvent"),
	}
}

// DB is the database the rows live in (advisory locks around a count and the write it gates).
func (r *Repo) DB() *pgdoc.DB { return r.db }

// ensure creates the backing tables on first use. Insert/Update open a
// transaction as their first statement, where the store's on-demand
// table-create can't fire (a failed statement aborts the tx), so the tables
// must exist beforehand. Until that has worked once in this process, every
// write tries it: one that failed (the database away for a moment, a caller
// whose context ended) must not fail every later write of the process.
func (r *Repo) ensure(ctx context.Context) error {
	if r.ensured.Load() {
		return nil
	}
	if err := r.resources.Ensure(ctx); err != nil {
		return err
	}
	if err := r.history.Ensure(ctx); err != nil {
		return err
	}
	r.ensured.Store(true)
	return nil
}

// toDbRecord is the set-patch used by both Insert and Update — EXACTLY the persisted
// fields (NOT pricePlan, NOT availabilityZone, NOT _id, NOT createdAt).
//
// createdAt is IMMUTABLE: stamped only when Insert actually creates the row. Including it
// here would let any writer with a nil/stale CreatedAt null or drift the creation date on
// every re-cache (sync updates, notification ingest, action re-inserts) — which blanks the
// UI Created-At column AND breaks createdAt-based billing accrual.
func toDbRecord(r *CloudResource) pgdoc.M {
	return pgdoc.M{
		"serviceId":  r.ServiceID,
		"externalId": r.ExternalID,
		"type":       r.Type,
		"region":     r.Region,
		"projectId":  r.ProjectID,
		"userId":     r.UserID,
		"updatedAt":  r.UpdatedAt,
		"info":       r.Info,
		"data":       r.Data,
	}
}

// StampCreatedAtIfNull backfills a missing createdAt (docs nulled by pre-fix writers). No-op when
// the field is already set — creation dates stay immutable.
func (r *Repo) StampCreatedAtIfNull(ctx context.Context, serviceID, externalID string, t time.Time) error {
	_, err := r.resources.SetFieldsOne(ctx,
		pgdoc.M{"serviceId": serviceID, "externalId": externalID, "createdAt": nil},
		pgdoc.M{"createdAt": t}, nil)
	return err
}

// matchByServiceExternal is the (externalId == , serviceId ∈ [serviceId]) filter. The
// single-element $in matches serviceId against a one-element set.
func matchByServiceExternal(r *CloudResource) pgdoc.M {
	return pgdoc.M{
		"externalId": r.ExternalID,
		"serviceId":  pgdoc.M{"$in": []string{r.ServiceID}},
	}
}

// Insert is the upsert path: a row-locked find on {externalId, serviceId∈[id]} then
// update-or-insert, in one transaction. Creates or replaces the matching doc and returns
// the post-image. createdAt is written only on the insert leg (immutable thereafter).
func (r *Repo) Insert(ctx context.Context, res *CloudResource) (*CloudResource, error) {
	return r.Upsert(ctx, res, nil)
}

// Upsert is Insert for a caller that read no row for res: should one be there by now (a retype just moved its row
// onto this id), merge(stored, res) first carries over what res does not know (CacheMerger).
func (r *Repo) Upsert(ctx context.Context, res *CloudResource, merge func(cached, fresh map[string]any)) (*CloudResource, error) {
	return r.upsert(ctx, res, merge, false)
}

// UpsertOwn is Upsert for a writer that may only write rows of res.ProjectID (an inline write of a Proxmox project's
// disks: a volid names a VM number, and a freed number goes to the next VM of any project). The project is compared
// here, on the row found for update under the id lock: a compare on an earlier read let a row committed in between,
// or one the read failed to return, be written after all. A row of another project gives ExternalIDHeldError before
// the merge and before any write, so nothing of that row reaches res either. A row of the project keeps everything
// but its data and updatedAt.
func (r *Repo) UpsertOwn(ctx context.Context, res *CloudResource, merge func(cached, fresh map[string]any)) (*CloudResource, error) {
	return r.upsert(ctx, res, merge, true)
}

func (r *Repo) upsert(ctx context.Context, res *CloudResource, merge func(cached, fresh map[string]any), own bool) (*CloudResource, error) {
	if err := r.ensure(ctx); err != nil {
		return nil, err
	}
	var out CloudResource
	err := r.db.WithTx(ctx, func(tc context.Context) error {
		if err := r.db.LockXact(tc, externalIDLock(res.ServiceID, res.ExternalID)); err != nil {
			return err
		}
		var cur CloudResource
		id, found, err := r.resources.FindOneForUpdate(tc, matchByServiceExternal(res), &cur)
		if err != nil {
			return err
		}
		// A server's refresh or rename that comes after its delete must not bring the row, and its bill, back.
		if merge != nil && res.Type == TypeServer && res.ID != "" && (!found || id != res.ID) {
			return ErrRowGone
		}
		if found {
			if own && res.ProjectID != "" && cur.ProjectID != res.ProjectID {
				return &ExternalIDHeldError{ExternalID: res.ExternalID, ProjectID: cur.ProjectID, RowID: id}
			}
			if merge != nil && res.Data != nil {
				merge(cur.Data, res.Data)
			}
			if err := r.settleAddons(tc, &cur, res.Data); err != nil {
				return err
			}
			rec := toDbRecord(res)
			if own {
				cur.Data, cur.UpdatedAt = res.Data, res.UpdatedAt
				rec = toDbRecord(&cur)
			}
			if _, err := r.resources.SetByID(tc, id, rec, nil); err != nil {
				return err
			}
		} else {
			doc := toDbRecord(res)
			if res.CreatedAt != nil {
				doc["createdAt"] = res.CreatedAt
			}
			if id, err = r.resources.InsertOne(tc, doc); err != nil {
				return err
			}
		}
		_, err = r.resources.Get(tc, id, &out)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Update is the optimistic-concurrency path: the same filter, row-locked, PLUS the
// stored-updatedAt ≤ incoming-updatedAt guard (compared in Go), NO insert. Returns
// (nil,nil) when no doc matches or a newer doc already exists (the OCC guard rejected the
// write) so the caller can fall back to re-reading the latest.
func (r *Repo) Update(ctx context.Context, res *CloudResource) (*CloudResource, error) {
	return r.update(ctx, res, false)
}

// UpdateOwn is Update for a writer that may only write rows of res.ProjectID (a project's sync). The project is
// compared on the row found for update, as UpsertOwn does: a row of another project gives ExternalIDHeldError and is
// not written.
func (r *Repo) UpdateOwn(ctx context.Context, res *CloudResource) (*CloudResource, error) {
	return r.update(ctx, res, true)
}

func (r *Repo) update(ctx context.Context, res *CloudResource, own bool) (*CloudResource, error) {
	if err := r.ensure(ctx); err != nil {
		return nil, err
	}
	var out *CloudResource
	err := r.db.WithTx(ctx, func(tc context.Context) error {
		var cur CloudResource
		id, found, err := r.resources.FindOneForUpdate(tc, matchByServiceExternal(res), &cur)
		if err != nil || !found {
			return err
		}
		if own && res.ProjectID != "" && cur.ProjectID != res.ProjectID {
			return &ExternalIDHeldError{ExternalID: res.ExternalID, ProjectID: cur.ProjectID, RowID: id}
		}
		// OCC guard: proceed only when stored updatedAt ≤ incoming. An incoming write without a
		// timestamp is rejected. A stored row without one is older than any read: rejecting it
		// would leave the row out of every sync, for good.
		if res.UpdatedAt == nil || (cur.UpdatedAt != nil && cur.UpdatedAt.After(*res.UpdatedAt)) {
			return nil // OCC reject (DB newer) — caller re-reads latest
		}
		if err := r.settleAddons(tc, &cur, res.Data); err != nil {
			return err
		}
		if _, err := r.resources.SetByID(tc, id, toDbRecord(res), nil); err != nil {
			return err
		}
		var post CloudResource
		if _, err := r.resources.Get(tc, id, &post); err != nil {
			return err
		}
		out = &post
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ErrRowGone: ChangeExternalID found no row to keep (a sync archived it first).
var ErrRowGone = errors.New("cloud: the resource's row is gone")

// externalIDLock serialises the writers of one (service, external id): an upsert and a rename to that id.
func externalIDLock(serviceID, externalID string) string {
	return "cloudResource:" + serviceID + ":" + externalID
}

// ExternalIDHeldError: ChangeExternalID, UpsertOwn or UpdateOwn found the id on a row of another project and changed nothing.
// Its text names neither that project nor its row: the fields are for the operator's log, not for an answer.
type ExternalIDHeldError struct{ ExternalID, ProjectID, RowID string }

func (e *ExternalIDHeldError) Error() string {
	return "cloud: a row of another project holds external id " + e.ExternalID
}

// ChangeExternalID follows a resource whose provider id changed, keeping the row and so its id. A row
// a sync already made for the new id goes: it is the same resource seen too early. When the row itself
// is gone (ErrRowGone) nothing changes, so the sync's row stays the one resource left. A row of another
// project under the new id is not this resource (on Proxmox a volid names a VM number, and a freed number
// goes to the next VM of any project: it is the stale row of a destroyed disk). It stays, and so does res
// (ExternalIDHeldError): two rows under one id would make every read by id take either.
func (r *Repo) ChangeExternalID(ctx context.Context, res *CloudResource, externalID string) error {
	return r.db.WithTx(ctx, func(tc context.Context) error {
		// Without the lock an upsert of externalID running now does not see this row under it yet, and adds a second.
		if err := r.db.LockXact(tc, externalIDLock(res.ServiceID, externalID)); err != nil {
			return err
		}
		var cur CloudResource
		if found, err := r.resources.Get(tc, res.ID, &cur); err != nil {
			return err
		} else if !found {
			return ErrRowGone
		}
		under := pgdoc.M{"externalId": externalID, "serviceId": res.ServiceID, "_id": pgdoc.M{"$ne": res.ID}}
		var held []CloudResource
		if err := r.resources.Find(tc, under, &held); err != nil {
			return err
		}
		for i := range held {
			if held[i].ProjectID != cur.ProjectID {
				return &ExternalIDHeldError{ExternalID: externalID, ProjectID: held[i].ProjectID, RowID: held[i].ID}
			}
		}
		if _, err := r.resources.DeleteMany(tc, under); err != nil {
			return err
		}
		now := time.Now().UTC()
		if _, err := r.resources.SetByID(tc, res.ID, pgdoc.M{"externalId": externalID, "externalIdSince": now}, []string{"movingSince"}); err != nil {
			return err
		}
		res.ExternalID, res.ExternalIDSince, res.MovingSince = externalID, &now, nil
		return nil
	})
}

// MarkMoving sets (t) or clears (nil) CloudResource.MovingSince.
func (r *Repo) MarkMoving(ctx context.Context, res *CloudResource, t *time.Time) error {
	var err error
	if t == nil {
		_, err = r.resources.SetByID(ctx, res.ID, nil, []string{"movingSince"})
	} else {
		_, err = r.resources.SetByID(ctx, res.ID, pgdoc.M{"movingSince": *t}, nil)
	}
	if err == nil {
		res.MovingSince = t
	}
	return err
}

// MarkMovingIfUnchanged is MarkMoving on the condition that the row still has the mark res has, none included: one
// statement, which reports whether it wrote. An error leaves open whether it did.
func (r *Repo) MarkMovingIfUnchanged(ctx context.Context, res *CloudResource, t *time.Time) (bool, error) {
	filter := pgdoc.M{"_id": res.ID, "movingSince": nil}
	if res.MovingSince != nil {
		// The stored text, not the instant: a timestamptz would round the nanoseconds a mark is written with.
		filter["movingSince"] = res.MovingSince.Format(time.RFC3339Nano)
	}
	set, unset := pgdoc.M{"movingSince": t}, []string(nil)
	if t == nil {
		set, unset = nil, []string{"movingSince"}
	}
	ok, err := r.resources.SetFieldsOne(ctx, filter, set, unset)
	if ok {
		res.MovingSince = t
	}
	return ok, err
}

// SetPendingData replaces the data of res's row, by its id, while the row still has res's external id (a server create's
// build name): false when it is gone or moved on. No updatedAt compare: the row was stamped by another process, whose
// clock may run ahead of this one's.
func (r *Repo) SetPendingData(ctx context.Context, res *CloudResource, data map[string]any, t time.Time) (bool, error) {
	return r.resources.SetFieldsOne(ctx, pgdoc.M{"_id": res.ID, "externalId": res.ExternalID}, pgdoc.M{"data": data, "updatedAt": t}, nil)
}

// SetServerFault writes data.server.fault.message on a server row, by its id, while the row still carries task as
// the last accepted power task (CloudResource.PowerTask, a task digest): the one reason the row shows for a power
// task that failed after the API accepted it. false when a newer power action went through since: the stale task's
// fault is dropped. It touches nothing else of the row and ignores updatedAt (the fault is the latest word on the
// task, whatever clock stamped the row last); a sync carries it over (pve.CarryServerFault).
func (r *Repo) SetServerFault(ctx context.Context, id, task, message string) (bool, error) {
	return r.resources.SetFieldsOne(ctx, pgdoc.M{"_id": id, "powerTask": task}, pgdoc.M{"data.server.fault": map[string]any{"message": message}}, nil)
}

// SetPowerTask records task ("" for a no-op: unset) as the last accepted power task of a server row, by its id, and
// drops data.server.fault: a new power action took over, so an older task's late fault is dropped by the filter in
// SetServerFault and the old fault goes with its task. ErrRowGone when no row took it: the caller must then not leave
// the task to a job, whose fault would be dropped as stale.
func (r *Repo) SetPowerTask(ctx context.Context, id, task string) error {
	set, unset := pgdoc.M(nil), []string{"data.server.fault"}
	if task == "" {
		unset = append(unset, "powerTask")
	} else {
		set = pgdoc.M{"powerTask": task}
	}
	ok, err := r.resources.SetFieldsOne(ctx, pgdoc.M{"_id": id}, set, unset)
	if err == nil && !ok {
		return ErrRowGone
	}
	return err
}

// SetDataSince records how old the resource's data is (CloudResource.DataSince).
func (r *Repo) SetDataSince(ctx context.Context, res *CloudResource, t time.Time) error {
	if _, err := r.resources.SetByID(ctx, res.ID, pgdoc.M{"dataSince": t}, nil); err != nil {
		return err
	}
	res.DataSince = &t
	return nil
}

// FindByServiceIDAndExternalID returns the cached resource, or (nil,nil).
func (r *Repo) FindByServiceIDAndExternalID(ctx context.Context, serviceID, externalID string) (*CloudResource, error) {
	var out CloudResource
	found, err := r.resources.FindOne(ctx, pgdoc.M{"serviceId": serviceID, "externalId": externalID}, &out)
	if err != nil || !found {
		return nil, err
	}
	return &out, nil
}

// FindByID looks a cloud resource up by id — returns
// (nil,nil) when absent (the admin /cloud-resource/{id} maps that to an empty {} envelope, NOT 404).
func (r *Repo) FindByID(ctx context.Context, id string) (*CloudResource, error) {
	var out CloudResource
	found, err := r.resources.Get(ctx, id, &out)
	if err != nil || !found {
		return nil, err
	}
	return &out, nil
}

// ExistsByServiceIDAndExternalID reports whether a resource with that service + external id is cached.
func (r *Repo) ExistsByServiceIDAndExternalID(ctx context.Context, serviceID, externalID string) (bool, error) {
	return r.resources.Exists(ctx, pgdoc.M{"serviceId": serviceID, "externalId": externalID})
}

// FindAllByProjectID / FindAllByUserID return every cached resource for a project or user.
func (r *Repo) FindAllByProjectID(ctx context.Context, projectID string) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"projectId": projectID})
}

func (r *Repo) FindAllByUserID(ctx context.Context, userID string) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"userId": userID})
}

// PageByProjectAndType keyset-pages a project's cached resources (optionally one type), cursor on
// _id / newest-first — the BE-paged cloud-resource list (SERVER/VOLUME/… at scale).
func (r *Repo) PageByProjectAndType(ctx context.Context, projectID, resourceType string, p paging.Params) ([]CloudResource, *string, *string, error) {
	filter := pgdoc.M{"projectId": projectID}
	if resourceType != "" {
		filter["type"] = resourceType
	}
	return paging.Keyset(ctx, r.resources, filter, p, func(c CloudResource) string { return c.ID })
}

// PageByUserAndType keyset-pages a user-scoped resource type (KEYPAIR carries userId, blank projectId).
func (r *Repo) PageByUserAndType(ctx context.Context, userID, resourceType string, p paging.Params) ([]CloudResource, *string, *string, error) {
	filter := pgdoc.M{"userId": userID}
	if resourceType != "" {
		filter["type"] = resourceType
	}
	return paging.Keyset(ctx, r.resources, filter, p, func(c CloudResource) string { return c.ID })
}

// FindByProjectAndService returns the
// resources a service's billing pass iterates.
func (r *Repo) FindByProjectAndService(ctx context.Context, projectID, serviceID string) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"projectId": projectID, "serviceId": serviceID})
}

// FindByProjectAndType returns a project's cloud resources of one type (the metrics job
// reads SERVER + PORT per project).
func (r *Repo) FindByProjectAndType(ctx context.Context, projectID, resourceType string) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"projectId": projectID, "type": resourceType})
}

// FindByServiceAndType returns the cached resources of one type for a service — the set a sync
// pass reconciles against the live cloud list (to detect resources that vanished).
func (r *Repo) FindByServiceAndType(ctx context.Context, serviceID, resourceType string) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"serviceId": serviceID, "type": resourceType})
}

// FindByServiceProjectAndType is the PROJECT-scoped vanished-scan (filter projectId +
// serviceId + type). Reconcile uses this instead of FindByServiceAndType so a project's sync only
// ever delete-archives ITS OWN cached resources — two projects sharing a serviceId no longer clobber
// each other (the cross-project delete leak in the audit §5).
func (r *Repo) FindByServiceProjectAndType(ctx context.Context, serviceID, projectID, resourceType string) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"serviceId": serviceID, "projectId": projectID, "type": resourceType})
}

// MarkPausedBySuspension records or clears that a suspension walk paused this VM.
func (r *Repo) MarkPausedBySuspension(ctx context.Context, res *CloudResource, paused bool) error {
	if paused {
		_, err := r.resources.SetFieldsOne(ctx, matchByServiceExternal(res), pgdoc.M{"pausedBySuspension": true}, nil)
		return err
	}
	_, err := r.resources.SetFieldsOne(ctx, matchByServiceExternal(res), nil, []string{"pausedBySuspension"})
	return err
}

// FindPausedBySuspension lists the VMs a suspension walk paused and no resume has seen back yet.
func (r *Repo) FindPausedBySuspension(ctx context.Context) ([]CloudResource, error) {
	return r.findAll(ctx, pgdoc.M{"pausedBySuspension": true})
}

func (r *Repo) findAll(ctx context.Context, filter pgdoc.M) ([]CloudResource, error) {
	out := []CloudResource{}
	if err := r.resources.Find(ctx, filter, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteAndArchive hard-deletes the resource from `cloudResource` then archives it into
// `cloudResourceHistory`. The archive is idempotent per
// cloudResourceId. `now` is the archive (deletedAt) timestamp — pass time.Now().UTC().
// Both commit together: a sync that finds the row gone also finds the history its recreate guard
// (WasUserDeletedAfter) reads, so a list taken before a delete cannot write the row back.
func (r *Repo) DeleteAndArchive(ctx context.Context, res *CloudResource, now time.Time) error {
	if err := r.ensure(ctx); err != nil {
		return err
	}
	return r.db.WithTx(ctx, func(tc context.Context) error {
		res, err := r.withStoredAddons(tc, res)
		if err != nil {
			return err
		}
		if res.ID != "" {
			if _, err := r.resources.DeleteByID(tc, res.ID); err != nil {
				return err
			}
		}
		return r.archive(tc, res, now)
	})
}

// archive writes a one-time history copy:
// no-op if a record already exists for this cloudResourceId; copies only
// cloudResourceId/region/serviceId/type/data/createdAt/externalId/projectId + deletedAt.
func (r *Repo) archive(ctx context.Context, res *CloudResource, now time.Time, sourceHash ...string) error {
	exists, err := r.history.Exists(ctx, pgdoc.M{"cloudResourceId": res.ID})
	if err != nil {
		return err
	}
	if exists {
		return nil // idempotent per cloudResourceId
	}
	hash := ""
	if len(sourceHash) == 1 {
		hash = sourceHash[0]
	}
	_, err = r.history.InsertOne(ctx, History{
		SourceSnapshotHash: hash,
		CloudResourceID:    res.ID,
		Region:             res.Region,
		ServiceID:          res.ServiceID,
		Type:               res.Type,
		Data:               res.Data,
		CreatedAt:          res.CreatedAt,
		ExternalID:         res.ExternalID,
		ProjectID:          res.ProjectID,
		DeletedAt:          &now,
	})
	return err
}

// WasUserDeletedAfter is the recreation guard: true iff the
// most-recent history record for (serviceId, externalId) was deleted strictly AFTER the
// sync snapshot time — i.e. the user deleted it after the cloud snapshot, so a stale sync
// must not recreate it. nil snapshot → false.
func (r *Repo) WasUserDeletedAfter(ctx context.Context, serviceID, externalID string, snapshotAt *time.Time) (bool, error) {
	if snapshotAt == nil {
		return false, nil
	}
	var h History
	found, err := r.history.FindOne(ctx, pgdoc.M{"serviceId": serviceID, "externalId": externalID}, &h,
		pgdoc.Sort(pgdoc.DescK("deletedAt", pgdoc.KTime)))
	if err != nil || !found {
		return false, err
	}
	return h.DeletedAt != nil && h.DeletedAt.After(*snapshotAt), nil
}

// typeCounts aggregates count-by-type for one scoping field (projectId/userId — internal
// callers only, never user input). Never nil.
func (r *Repo) typeCounts(ctx context.Context, field, value string) (map[string]int64, error) {
	// The table appears on first write; make counts on a fresh DB read as empty, not error.
	if err := r.resources.Ensure(ctx); err != nil {
		return nil, err
	}
	rows, err := r.db.Pool.Query(ctx,
		`SELECT doc->>'type', count(*) FROM "cloudResource" WHERE doc->>'`+field+`' = $1 GROUP BY 1`, value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var typ *string
		var n int64
		if err := rows.Scan(&typ, &n); err != nil {
			return nil, err
		}
		t := ""
		if typ != nil {
			t = *typ
		}
		out[t] = n
	}
	return out, rows.Err()
}

// CountsForProject returns per-type counts for a project (raw, no adjustments) — backs
// ProjectStats.
func (r *Repo) CountsForProject(ctx context.Context, projectID string) (map[string]int64, error) {
	return r.typeCounts(ctx, "projectId", projectID)
}

// CountsForUser returns per-type counts for a user's identity resources (keypairs,
// app-credentials, users, credentials).
func (r *Repo) CountsForUser(ctx context.Context, userID string) (map[string]int64, error) {
	return r.typeCounts(ctx, "userId", userID)
}

// CountByType groups by
// (type, serviceId), subtracts 1 from each SECURITY_GROUP group (the default sg), sums by
// type, then add "TOTAL" = sum of all. Empty project → {"TOTAL":0}.
func (r *Repo) CountByType(ctx context.Context, projectID string) (map[string]int64, error) {
	if err := r.resources.Ensure(ctx); err != nil {
		return nil, err
	}
	rows, err := r.db.Pool.Query(ctx,
		`SELECT doc->>'type', count(*) FROM "cloudResource" WHERE doc->>'projectId' = $1`+
			` GROUP BY doc->>'type', doc->>'serviceId'`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counter := map[string]int64{}
	var total int64
	for rows.Next() {
		var typ *string
		var c int64
		if err := rows.Scan(&typ, &c); err != nil {
			return nil, err
		}
		t := ""
		if typ != nil {
			t = *typ
		}
		if t == TypeSecurityGroup {
			c-- // the always-present default security group is not counted
		}
		counter[t] += c
		total += c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counter["TOTAL"] = total
	return counter, nil
}
