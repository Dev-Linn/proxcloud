package templateupdates

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// Opt-in REAL PostgreSQL tests (TEMPLATEUPDATES_TEST_POSTGRES = an explicit disposable loopback
// DSN; a throwaway database is created and dropped). They never start containers themselves.
func pgFixture(t *testing.T) (*pgdoc.DB, *durablejobs.Store) {
	t.Helper()
	dsn := os.Getenv("TEMPLATEUPDATES_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set TEMPLATEUPDATES_TEST_POSTGRES to a disposable loopback PostgreSQL DSN")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		t.Fatal("TEMPLATEUPDATES_TEST_POSTGRES must be an explicit loopback PostgreSQL URL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "tu_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := pgdoc.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		admin.Close()
	})
	jobs := durablejobs.New(db)
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.C(ReceiptCollection).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	return db, jobs
}

func enqueue(t *testing.T, db *pgdoc.DB, jobs *durablejobs.Store, p VMPayload) string {
	t.Helper()
	raw, _ := json.Marshal(p)
	var id string
	err := db.WithTx(context.Background(), func(tc context.Context) error {
		var err error
		id, err = jobs.EnqueueTx(tc, durablejobs.TemplateUpdateVM, p.Key(), raw, 3)
		if err != nil {
			return err
		}
		return PGReceipts{DB: db}.Save(tc, &Receipt{ID: id, Kind: "vm", Payload: p, Step: StepQueued, CreatedAt: time.Now().UTC()})
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Checkpoint commits only under a live lease; after expiry a fresh acquisition (new owner,
// higher epoch) takes over, and the stale acquisition's Checkpoint/Complete/Fail all fail and
// roll back their receipt writes.
func TestPGCheckpointFencesStaleAcquisition(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	_, _, _, _, p := setup(t)
	id := enqueue(t, db, jobs, p)
	rec := PGReceipts{DB: db}

	j1, err := jobs.ClaimKinds(ctx, 300*time.Millisecond, []string{durablejobs.TemplateUpdateVM})
	if err != nil || j1 == nil || j1.ID != id {
		t.Fatalf("claim: %+v %v", j1, err)
	}
	if err := jobs.Checkpoint(ctx, j1, func(tc context.Context) error {
		r, _ := rec.Load(tc, id)
		r.Step, r.Epoch = StepUploading, j1.Epoch
		return rec.Save(tc, r)
	}); err != nil {
		t.Fatalf("live checkpoint: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	// Expired: the stale acquisition is refused and its write rolled back.
	err = jobs.Checkpoint(ctx, j1, func(tc context.Context) error {
		r, _ := rec.Load(tc, id)
		r.Step = StepTemplated
		return rec.Save(tc, r)
	})
	if !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("expired checkpoint: %v", err)
	}
	if r, _ := rec.Load(ctx, id); r.Step != StepUploading {
		t.Fatalf("stale write committed: %+v", r)
	}
	j2, err := jobs.ClaimKinds(ctx, time.Minute, []string{durablejobs.TemplateUpdateVM})
	if err != nil || j2 == nil || j2.Epoch <= j1.Epoch || j2.Owner == j1.Owner {
		t.Fatalf("re-claim: %+v %v", j2, err)
	}
	if err := jobs.Renew(ctx, j1, time.Minute); !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("stale renew: %v", err)
	}
	if err := jobs.Fail(ctx, j1, 0, true, "stale"); !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("stale fail: %v", err)
	}
	if err := jobs.Complete(ctx, j1, nil); !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("stale complete: %v", err)
	}
	// The live acquisition proceeds and fails permanently with a fixed code.
	if err := jobs.Checkpoint(ctx, j2, nil); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Fail(ctx, j2, 0, true, "digest_mismatch"); err != nil {
		t.Fatal(err)
	}
	got, _ := jobs.Get(ctx, id)
	if got.State != "dead" || got.LastError != "digest_mismatch" {
		t.Fatalf("final: %+v", got)
	}
	if err := jobs.Fail(ctx, j2, 0, true, "Not A Code: secret"); err == nil {
		t.Fatal("free-form failure text accepted")
	}
}

// End to end on PostgreSQL: the runner drives the fake PVE through the real store, a lost
// lease mid-run stops it, and a second acquisition resumes and completes.
func TestPGRunnerResumesAfterLeaseLoss(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	x, pv, blobs, _, p := setup(t)
	x.Receipts = PGReceipts{DB: db}
	id := enqueue(t, db, jobs, p)

	// First acquisition: expire its lease (from another session) right inside CreateVM.
	pv.createHook = func() {
		if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, id); err != nil {
			t.Error(err)
		}
	}
	r := &Runner{Store: jobs, Receipts: PGReceipts{DB: db}, Lease: 10 * time.Second,
		Build: func(context.Context, VMPayload) (*Executor, error) { return x, nil }}
	if did, err := r.RunOnce(ctx); !did || err != nil {
		t.Fatalf("first: %v %v", did, err)
	}
	mutationsAtLoss := pv.mutations
	j, _ := jobs.Get(ctx, id)
	if j.State != "running" {
		t.Fatalf("a lost acquisition changed the job: %+v", j)
	}
	pv.createHook = nil
	// Second acquisition (the lease expired): resumes from the receipt, no second download.
	if did, err := r.RunOnce(ctx); !did || err != nil {
		t.Fatalf("second: %v %v", did, err)
	}
	if blobs.opens != 1 {
		t.Fatalf("downloaded %d times", blobs.opens)
	}
	j, _ = jobs.Get(ctx, id)
	got, _ := PGReceipts{DB: db}.Load(ctx, id)
	if j.State != "succeeded" || got.Step != StepSucceeded || j.Epoch < 2 {
		t.Fatalf("job %+v receipt %+v", j, got)
	}
	// Exactly one finished template, and no unfinished VM of this job left behind (the empty VM
	// the lost acquisition created was re-read as ours and replaced).
	finishedN, leftovers := 0, 0
	for _, vm := range pv.vms {
		if vm.cfg.Str("name") == TemplateName(p) && vm.template {
			finishedN++
		}
		if strings.Contains(vm.cfg.Str("tags"), OwnerTag(id)) {
			leftovers++
		}
	}
	if finishedN != 1 || leftovers != 0 || pv.mutations <= mutationsAtLoss {
		t.Fatalf("finished %d leftovers %d, calls %v", finishedN, leftovers, pv.calls)
	}
}

// pgService builds a Service whose registry is a fake serving the golden "os" artifact.
func pgService(t *testing.T, db *pgdoc.DB, jobs *durablejobs.Store) (*Service, VMRequest) {
	t.Helper()
	raw, sums, disk := golden(t, "os")
	reg := &fakeRegistry{}
	reg.add("proxcloud-vm-debian-13", dg('1'), "2026-11-11T01:00:00Z", "debian-13-os-20261111000000-aaaaaaaaaaaa", artifactManifest(raw, sums, disk, false), raw, sums)
	s := &Service{Token: func(context.Context) (string, string, error) { return "ghp_x", "i", nil }, Jobs: jobs, DB: db,
		Receipts: PGReceipts{DB: db}, VMEnabled: true, newRegistry: func(string) (Registry, error) { return reg, nil }}
	req := VMRequest{Package: "proxcloud-vm-debian-13", Digest: dg('1'), ConfirmDigest: dg('1'), ServiceID: strings.Repeat("svc", 40),
		Node: "pve1", ImportStorage: "nas-import", DiskStorage: "local-zfs"}
	return s, req
}

// Items 5, 6, 10: enqueue with a 120-char service id (hashed key), duplicates refused, concurrent
// enqueues produce exactly one job, and a DEAD job (receipt never marked failed) does not block a
// new attempt.
func TestPGEnqueueDedupAndDead(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	s, req := pgService(t, db, jobs)
	if err := db.C(ReceiptCollection).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	// Concurrent enqueues of the same artifact/node: exactly one wins.
	type res struct {
		r   *Receipt
		err error
	}
	out := make(chan res, 6)
	for i := 0; i < 6; i++ {
		go func() { r, err := s.EnqueueVM(ctx, req, "admin"); out <- res{r, err} }()
	}
	won := 0
	var first *Receipt
	for i := 0; i < 6; i++ {
		x := <-out
		if x.err == nil {
			won++
			first = x.r
		} else if !errors.Is(x.err, ErrDuplicate) {
			t.Fatalf("unexpected error: %v", x.err)
		}
	}
	if won != 1 {
		t.Fatalf("%d concurrent enqueues won", won)
	}
	// The job dies (lease expired on its last attempt) without the receipt being marked failed.
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET state='dead',finished_at=clock_timestamp(),last_error='lease_expired' WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := (PGReceipts{DB: db}).Load(ctx, first.ID); r.Step != StepQueued {
		t.Fatalf("receipt %+v", r)
	}
	second, err := s.EnqueueVM(ctx, req, "admin")
	if err != nil || second.ID == first.ID {
		t.Fatalf("a dead job blocked a new attempt: %v", err)
	}
	if _, err := s.EnqueueVM(ctx, req, "admin"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("live second job not deduplicated: %v", err)
	}
	// The dead one is listed for cleanup; the pending one is not.
	ids, err := PGReceipts{DB: db}.DeadUncleaned(ctx)
	if err != nil || len(ids) != 1 || ids[0] != first.ID {
		t.Fatalf("dead uncleaned %v %v", ids, err)
	}
}

// ClaimDead re-acquires a dead job fenced (new owner/epoch), never as a normal run, and a crash
// mid-cleanup expires it straight back to dead; Replay still works afterwards.
func TestPGClaimDeadIsFencedAndNeverRuns(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	_, _, _, _, p := setup(t)
	id := enqueue(t, db, jobs, p)
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET state='dead',attempts=1,finished_at=clock_timestamp(),last_error='lease_expired' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	j, err := jobs.ClaimDead(ctx, id, 200*time.Millisecond)
	if err != nil || j == nil || j.State != "running" || j.Attempts != j.MaxAttempts {
		t.Fatalf("claim dead: %+v %v", j, err)
	}
	if again, _ := jobs.ClaimDead(ctx, id, time.Minute); again != nil {
		t.Fatal("a running cleanup was claimed twice")
	}
	if err := jobs.Checkpoint(ctx, j, nil); err != nil {
		t.Fatalf("fenced checkpoint: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // the cleanup "crashes": its lease expires
	if n, err := jobs.ClaimKinds(ctx, time.Minute, []string{durablejobs.TemplateUpdateVM}); err != nil || n != nil {
		t.Fatalf("an expired cleanup acquisition became a normal run: %+v %v", n, err)
	}
	got, _ := jobs.Get(ctx, id)
	if got.State != "dead" || got.LastError != "lease_expired" {
		t.Fatalf("after crash: %+v", got)
	}
	if err := jobs.Checkpoint(ctx, j, nil); !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("stale cleanup acquisition still fenced in: %v", err)
	}
	if err := jobs.Replay(ctx, id, "admin", "operator retry after cleanup", func(*durablejobs.Job) error { return nil }); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

// Item 9: the upload lock is exclusive across sessions and released by its release func.
func TestPGUploadAdvisoryLock(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := context.Background()
	rel, ok, err := db.TryAdvisoryLock(ctx, "templateupdate-upload:s/n/st")
	if err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	if _, ok2, err := db.TryAdvisoryLock(ctx, "templateupdate-upload:s/n/st"); err != nil || ok2 {
		t.Fatalf("second acquired the held lock: %v %v", ok2, err)
	}
	if rel3, ok3, _ := db.TryAdvisoryLock(ctx, "templateupdate-upload:s/n/other"); !ok3 {
		t.Fatal("another storage's lock was blocked")
	} else {
		rel3()
	}
	rel()
	rel() // idempotent
	rel4, ok4, err := db.TryAdvisoryLock(ctx, "templateupdate-upload:s/n/st")
	if err != nil || !ok4 {
		t.Fatalf("after release: %v %v", ok4, err)
	}
	rel4()
}

// The runner's dead-job pass on PostgreSQL: cleans the leftovers of a dead job and marks it.
func TestPGRunnerCleansDeadJob(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	x, pv, _, _, p := setup(t)
	x.Receipts = PGReceipts{DB: db}
	id := enqueue(t, db, jobs, p)
	pv.vms[9201] = &fakeVM{node: "pve1", cfg: pve.VMConfig{"pool": "pc-templates", "tags": "proxcloud;" + OwnerTag(id)}}
	pv.vms[9202] = &fakeVM{node: "pve1", cfg: pve.VMConfig{"pool": "pc-tenant", "tags": "proxcloud;" + OwnerTag(id)}} // a clone
	rec := PGReceipts{DB: db}
	r0, _ := rec.Load(ctx, id)
	r0.Step, r0.VMID = StepCreating, 9201
	_ = rec.Save(ctx, r0)
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET state='dead',finished_at=clock_timestamp(),last_error='lease_expired' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: jobs, Receipts: rec, Lease: 10 * time.Second, Dead: rec.DeadUncleaned, ClaimDead: jobs.ClaimDead,
		Build: func(context.Context, VMPayload) (*Executor, error) { return x, nil }}
	if did, err := r.RunOnce(ctx); !did || err != nil {
		t.Fatalf("cleanup pass: %v %v", did, err)
	}
	if _, ok := pv.vms[9201]; ok {
		t.Fatal("dead job's unfinished VM survived")
	}
	if _, ok := pv.vms[9202]; !ok {
		t.Fatal("a clone outside pc-templates was destroyed")
	}
	got, _ := rec.Load(ctx, id)
	j, _ := jobs.Get(ctx, id)
	if !got.Cleaned || got.Step != StepFailed || j.State != "dead" || j.LastError != "cleaned_up" {
		t.Fatalf("receipt %+v job %+v", got, j)
	}
	if ids, _ := rec.DeadUncleaned(ctx); len(ids) != 0 {
		t.Fatalf("still listed: %v", ids)
	}
	if did, _ := r.RunOnce(ctx); did {
		t.Fatal("cleaned job processed again")
	}
}

// NEW BLOCKER regression (PostgreSQL): with the provider gone transiently, repeated RunOnce calls
// report no work (did=false, so Run sleeps) and claim the dead job ONCE within the throttle window;
// with the provider gone for good, the receipt is marked cleaned (warning) and never claimed again.
func TestPGCleanupDeadThrottled(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	_, _, _, _, p := setup(t)
	rec := PGReceipts{DB: db}
	id := enqueue(t, db, jobs, p)
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET state='dead',finished_at=clock_timestamp(),last_error='pve_import_refused' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	claims := 0
	r := &Runner{Store: jobs, Receipts: rec, Lease: 10 * time.Second, Dead: rec.DeadUncleaned,
		ClaimDead: func(ctx context.Context, id string, ttl time.Duration) (*durablejobs.Job, error) {
			j, err := jobs.ClaimDead(ctx, id, ttl)
			if j != nil {
				claims++
			}
			return j, err
		},
		Build: func(context.Context, VMPayload) (*Executor, error) {
			t.Fatal("cleanup must use BuildCleanup")
			return nil, nil
		},
		BuildCleanup: func(context.Context, VMPayload) (*Executor, error) { return nil, errors.New("provider unreachable") }}
	for i := 0; i < 5; i++ {
		did, err := r.RunOnce(ctx)
		if did || err != nil {
			t.Fatalf("round %d: did=%v err=%v (hot loop)", i, did, err)
		}
	}
	j, _ := jobs.Get(ctx, id)
	if claims != 1 || j.State != "dead" || j.LastError != "cleanup_pending" {
		t.Fatalf("claims=%d job=%+v", claims, j)
	}
	// After the throttle window it is retried once; now the provider is gone for good.
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET finished_at=clock_timestamp()-interval '11 minutes' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	r.BuildCleanup = func(context.Context, VMPayload) (*Executor, error) {
		return nil, &Permanent{Code: "provider_missing", Message: "the target Proxmox provider no longer exists"}
	}
	if did, err := r.RunOnce(ctx); !did || err != nil {
		t.Fatalf("permanent: did=%v err=%v", did, err)
	}
	got, _ := rec.Load(ctx, id)
	j, _ = jobs.Get(ctx, id)
	if !got.Cleaned || len(got.Warnings) == 0 || !strings.Contains(got.Warnings[0], "provider_missing") || j.LastError != "cleaned_up" {
		t.Fatalf("receipt %+v job %+v", got, j)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET finished_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if did, _ := r.RunOnce(ctx); did {
			t.Fatal("a cleaned job was claimed again")
		}
	}
	if claims != 2 {
		t.Fatalf("claims=%d", claims)
	}
}

// The cleanup acquisition keeps extending its lease while cleanup is in progress.
func TestPGCleanupDeadRenewsLease(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	x, pv, _, _, p := setup(t)
	rec := PGReceipts{DB: db}
	x.Receipts = rec
	id := enqueue(t, db, jobs, p)
	pv.vms[9201] = &fakeVM{node: "pve1", cfg: pve.VMConfig{"pool": "pc-templates", "tags": "proxcloud;" + OwnerTag(id)}}
	pv.vms[9202] = &fakeVM{node: "pve1", cfg: pve.VMConfig{"pool": "pc-tenant", "tags": "proxcloud;" + OwnerTag(id)}}
	r0, err := rec.Load(ctx, id)
	if err != nil || r0 == nil {
		t.Fatalf("load seeded receipt: %v (found=%v)", err, r0 != nil)
	}
	r0.Step, r0.VMID = StepCreating, 9201
	if err := rec.Save(ctx, r0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET state='dead',finished_at=clock_timestamp(),last_error='lease_expired' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	var originalOwner string
	var originalEpoch int64
	var originalDeadline time.Time
	renewed := make(chan *durablejobs.Job, 2)
	x.PVE = &renewalGatedPVE{fakePVE: pv, beforeDelete: func(work context.Context) {
		var first *durablejobs.Job
		select {
		case first = <-renewed:
		case <-work.Done():
			t.Fatalf("waiting for the first cleanup lease renewal: %v", work.Err())
		}
		select {
		case second := <-renewed:
			if first.Owner != originalOwner || first.Epoch != originalEpoch ||
				second.Owner != originalOwner || second.Epoch != originalEpoch {
				t.Fatal("renewal changed the cleanup acquisition's owner or epoch")
			}
			if !second.LeaseUntil.After(*first.LeaseUntil) {
				t.Fatal("second renewal did not extend the cleanup acquisition's lease")
			}
		case <-work.Done():
			t.Fatalf("waiting for the second cleanup lease renewal: %v", work.Err())
		}
		// Let the original deadline pass on the same clock that fences the final receipt write.
		if _, err := db.Pool.Exec(work, `SELECT pg_sleep_until($1)`, originalDeadline); err != nil {
			t.Fatalf("waiting for the original cleanup lease deadline: %v", err)
		}
	}}
	r := &Runner{Store: pgRenewalObserver{Store: jobs, db: db, renewed: renewed}, Receipts: rec, Lease: 3 * time.Second,
		Dead: rec.DeadUncleaned,
		ClaimDead: func(ctx context.Context, id string, ttl time.Duration) (*durablejobs.Job, error) {
			job, err := jobs.ClaimDead(ctx, id, ttl)
			if job != nil {
				if job.LeaseUntil == nil {
					t.Fatal("cleanup claim has no lease deadline")
				}
				originalOwner, originalEpoch, originalDeadline = job.Owner, job.Epoch, *job.LeaseUntil
			}
			return job, err
		},
		BuildCleanup: func(context.Context, VMPayload) (*Executor, error) { return x, nil }}
	if did, err := r.RunOnce(ctx); !did || err != nil {
		t.Fatalf("did=%v err=%v", did, err)
	}
	got, err := rec.Load(ctx, id)
	if err != nil || got == nil || !got.Cleaned {
		t.Fatalf("cleanup receipt: %+v err=%v", got, err)
	}
	if _, ok := pv.vms[9201]; ok {
		t.Fatal("dead job's unfinished VM survived")
	}
	if _, ok := pv.vms[9202]; !ok {
		t.Fatal("a clone outside pc-templates was destroyed")
	}
}

type pgRenewalObserver struct {
	*durablejobs.Store
	db      *pgdoc.DB
	renewed chan<- *durablejobs.Job
}

func (s pgRenewalObserver) Renew(ctx context.Context, j *durablejobs.Job, ttl time.Duration) error {
	var before time.Time
	if err := s.db.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
		return err
	}
	if err := s.Store.Renew(ctx, j, ttl); err != nil {
		return err
	}
	current, err := s.Get(ctx, j.ID)
	if err != nil {
		return err
	}
	if current.LeaseUntil == nil || current.LeaseUntil.Before(before.Add(ttl)) {
		return errors.New("renewal did not grant a full lease")
	}
	select {
	case s.renewed <- current:
	default:
	}
	return nil
}

type renewalGatedPVE struct {
	*fakePVE
	beforeDelete func(context.Context)
}

func (s *renewalGatedPVE) DeleteVM(ctx context.Context, node string, vmid int) (pve.UPID, error) {
	s.beforeDelete(ctx)
	return s.fakePVE.DeleteVM(ctx, node, vmid)
}

// Item b (PostgreSQL): a job that died after its final write (receipt Templated) blocks a re-import.
func TestPGEnqueueBlockedByTemplatedDeadJob(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	s, req := pgService(t, db, jobs)
	first, err := s.EnqueueVM(ctx, req, "admin")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.Receipts.Load(ctx, first.ID)
	r.Step = StepTemplated
	_ = s.Receipts.Save(ctx, r)
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET state='dead',finished_at=clock_timestamp(),last_error='lease_expired' WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueVM(ctx, req, "admin"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a templated dead job did not block a re-import: %v", err)
	}
}

// rowsPVE answers the two reads MarkTemplateGone makes: nextid for the VMID, then the VM rows.
type rowsPVE struct {
	LifecyclePVE
	free    bool
	freeErr error
	rows    []pve.ClusterResource
	err     error
}

func (f rowsPVE) VMIDFree(context.Context, int) (bool, error) { return f.free, f.freeErr }

func (f rowsPVE) ClusterResources(context.Context, string) ([]pve.ClusterResource, error) {
	return f.rows, f.err
}

// MarkTemplateGone: a finished import blocks a re-import until its template is verifiably deleted. A
// read error, an unknown provider or a VM that may still be the template change nothing; a deleted
// template frees the receipt (like a failed one) and the artifact is imported again.
func TestPGReimportOnlyAfterVerifiedGone(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	s, req := pgService(t, db, jobs)
	first, err := s.EnqueueVM(ctx, req, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkTemplateGone(ctx, nil, first.ID); err == nil {
		t.Fatal("an unfinished import was marked gone")
	}
	r, _ := s.Receipts.Load(ctx, first.ID)
	r.Step, r.VMID = StepSucceeded, 9210
	_ = s.Receipts.Save(ctx, r)
	p := r.Payload
	var asked string
	via := func(f rowsPVE) PVEResolver {
		return func(_ context.Context, svc string) (LifecyclePVE, error) {
			asked = svc
			return f, nil
		}
	}
	tpl := pve.ClusterResource{Type: "qemu", VMID: 9210, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p), Tags: TemplateTags(p)}
	for name, pvFor := range map[string]PVEResolver{
		"nextid error":     via(rowsPVE{freeErr: errors.New("unreachable")}),
		"read error":       via(rowsPVE{err: errors.New("unreachable")}),
		"template present": via(rowsPVE{rows: []pve.ClusterResource{tpl}}),
		"node down":        via(rowsPVE{rows: []pve.ClusterResource{{Type: "qemu", VMID: 9210, Node: "pve1", NodeDown: true}}}),
		// Held, but not in this token's view: moved out of pc-templates, or the token lost VM.Audit.
		"hidden":      via(rowsPVE{rows: []pve.ClusterResource{{Type: "qemu", VMID: 101, Node: "pve1", Name: "tenant-vm"}}}),
		"token blind": via(rowsPVE{rows: []pve.ClusterResource{}}),
		"provider missing": func(context.Context, string) (LifecyclePVE, error) {
			return nil, lcErr(404, "provider_missing", "gone")
		},
	} {
		if err := s.MarkTemplateGone(ctx, pvFor, first.ID); err == nil {
			t.Fatalf("%s: marked gone", name)
		}
		if _, err := s.EnqueueVM(ctx, req, "admin"); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("%s: re-import allowed: %v", name, err)
		}
	}
	if asked != p.ServiceID {
		t.Fatalf("read provider %q, not the receipt's", asked)
	}
	// Deleted (nextid: no guest anywhere holds VMID 9210): freed once, idempotently.
	gone := via(rowsPVE{free: true})
	for i := 0; i < 2; i++ {
		if err := s.MarkTemplateGone(ctx, gone, first.ID); err != nil {
			t.Fatalf("mark %d: %v", i, err)
		}
	}
	if r, _ := s.Receipts.Load(ctx, first.ID); !r.TemplateGone || r.Step != StepSucceeded || r.VMID != 9210 {
		t.Fatalf("receipt after mark: %+v", r)
	}
	second, err := s.EnqueueVM(ctx, req, "admin")
	if err != nil || second.ID == first.ID {
		t.Fatalf("re-import after a verified gone: %v", err)
	}
	if _, err := s.EnqueueVM(ctx, req, "admin"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("the re-import is not deduplicated: %v", err)
	}
	// The re-import may reuse VMID 9210: the old receipt is never shown as that template.
	states, err := s.States(ctx, map[string]ProviderRows{p.ServiceID: {Rows: []pve.ClusterResource{tpl}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range states {
		if st.ID == first.ID && st.State != StateTemplateMissing {
			t.Fatalf("gone receipt state %q", st.State)
		}
	}
}

// MarkTemplateGone with sibling imports of one artifact: A2 (pve2, 9210) is deleted, and B1, a later
// import of the same artifact on pve1, takes the lowest free VMID, 9210. The row at 9210 is B1's
// template, so A2 is freed and pve2 imports again; B1 itself stays.
func TestPGSiblingImportFreesReceipt(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	s, req := pgService(t, db, jobs)
	enqueueFinished := func(node string) *Receipt {
		req.Node = node
		r, err := s.EnqueueVM(ctx, req, "admin")
		if err != nil {
			t.Fatal(err)
		}
		r.Step, r.VMID = StepSucceeded, 9210
		if err := s.Receipts.Save(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	a2 := enqueueFinished("pve2")
	b1 := enqueueFinished("pve1")
	p := b1.Payload
	pv := func(context.Context, string) (LifecyclePVE, error) {
		return rowsPVE{rows: []pve.ClusterResource{{Type: "qemu", VMID: 9210, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p), Tags: TemplateTags(p)}}}, nil
	}
	if err := s.MarkTemplateGone(ctx, pv, b1.ID); err == nil {
		t.Fatal("B1's own template was marked gone")
	}
	if err := s.MarkTemplateGone(ctx, pv, a2.ID); err != nil {
		t.Fatalf("A2 stays blocked by B1's template: %v", err)
	}
	req.Node = "pve2"
	if _, err := s.EnqueueVM(ctx, req, "admin"); err != nil {
		t.Fatalf("pve2 re-import: %v", err)
	}
	req.Node = "pve1"
	if _, err := s.EnqueueVM(ctx, req, "admin"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("pve1 re-import beside B1: %v", err)
	}
}

// Defer (busy smoke lock): the job returns to pending without spending an attempt, a stale
// acquisition cannot defer, and a deferred smoke job is claimable again later.
func TestPGDeferKeepsAttempts(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	raw, _ := json.Marshal(smokePayloadFor("os"))
	id, err := jobs.Enqueue(ctx, durablejobs.TemplateUpdateSmoke, smokePayloadFor("os").Key(0), raw, SmokeMaxAttempts)
	if err != nil {
		t.Fatal(err)
	}
	j, err := jobs.ClaimKinds(ctx, time.Minute, []string{durablejobs.TemplateUpdateSmoke})
	if err != nil || j == nil || j.Attempts != 1 {
		t.Fatalf("claim: %+v %v", j, err)
	}
	if err := jobs.Defer(ctx, j, 0, "smoke_lock_busy"); err != nil {
		t.Fatal(err)
	}
	got, _ := jobs.Get(ctx, id)
	if got.State != "pending" || got.Attempts != 0 || got.LastError != "smoke_lock_busy" {
		t.Fatalf("after defer: %+v", got)
	}
	if err := jobs.Defer(ctx, j, 0, "smoke_lock_busy"); !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("stale defer: %v", err)
	}
	if err := jobs.Defer(ctx, j, 0, "Not A Code"); err == nil {
		t.Fatal("free-form code accepted")
	}
	j2, err := jobs.ClaimKinds(ctx, time.Minute, []string{durablejobs.TemplateUpdateSmoke})
	if err != nil || j2 == nil || j2.Attempts != 1 || j2.Epoch <= j.Epoch {
		t.Fatalf("re-claim: %+v %v", j2, err)
	}
	_ = db
}

// F48: the import a platform run made gets no automatic smoke test (it would clone beside the run's own build); the
// reason is on the import, the smoke network is not even read, and no smoke job is queued.
func TestPGAutoSmokeSkipsPlatformRunImports(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := context.Background()
	s, req := pgService(t, db, jobs)
	if err := db.C(ReceiptCollection).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	rec, err := s.EnqueueVM(ctx, req, PlatformRunActor+"pr-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AutoSmoke(ctx, rec.ID, func(context.Context, string, string) (SmokeNetwork, error) {
		t.Fatal("the smoke network was read for a platform run's import")
		return SmokeNetwork{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := (PGReceipts{DB: db}).Load(ctx, rec.ID)
	var queued int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM durable_job WHERE kind=$1`, durablejobs.TemplateUpdateSmoke).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if got.Smoke == nil || got.Smoke.Code != "smoke_not_started" || got.Smoke.JobID != "" || !strings.Contains(got.Smoke.Message, "platform run") || queued != 0 {
		t.Fatalf("smoke %+v, %d smoke jobs", got.Smoke, queued)
	}
}
