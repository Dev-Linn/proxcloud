// Package scheduler runs cron jobs guarded by a distributed lock (over the `shedLock`
// collection) so a job runs once across the fleet. robfig/cron/v3 (seconds-enabled, 6-field
// crons) is the trigger; internal/platform/lock is the cross-pod guard.
package scheduler

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
)

// Charge cron specs (6-field, seconds-first).
// NOTE: monthlyCharge uses the SAME expression as hourly (top of hour).
const (
	MinutelyChargeSpec = "30 * * * * *" // every minute at :30
	HourlyChargeSpec   = "0 0 * * * *"  // top of every hour
	MonthlyChargeSpec  = "0 0 * * * *"  // == hourly (intentional)
	UsageMetricsSpec   = "0 0 * * * *"  // top of every hour (usage metrics fetch)

	// SavingsExpirationSpec — daily at 00:00 (savings-contract expiration).
	SavingsExpirationSpec = "0 0 0 * * *"

	// SavingsExpiryRemindersSpec — daily at 00:00 (savings-contract expiry reminders):
	// SCHEDULE reminder docs for ACTIVE contracts nearing expiry.
	SavingsExpiryRemindersSpec = "0 0 0 * * *"

	// ReminderNotificationsSpec — hourly at :00 (reminder notifications): DISPATCH the due
	// reminders scheduled above (re-evaluates days-until-expiry each run → sends within the hour).
	ReminderNotificationsSpec = "0 0 * * * *"

	// TransactionScanSpec — every 20 minutes (payment-gateway transaction scanning):
	// reconcile stuck PENDING payment transactions.
	TransactionScanSpec = "0 */20 * * * *"

	// MonthlyBillSpec — daily at 00:30 (send bills): finalize each profile's previous-month
	// OPEN bill (OPEN→SENT/PAID) so it becomes collectable + dunnable. Not at 00:00: the charges at
	// 00:00 and 00:00:30 on the 1st still bill the month's last hour and minute onto that bill.
	MonthlyBillSpec = "0 30 0 * * *"

	// AutoSuspensionSpec — every 30 minutes (auto-suspension job).
	AutoSuspensionSpec = "0 */30 * * * *"

	// MonthlyCollectSpec — 07:00 on the 1st/5th/9th/13th/16th (collect job).
	MonthlyCollectSpec = "0 0 7 1,5,9,13,16 * *"

	// ServicesSyncSpec — every 15 minutes (services sync): sync every ENABLED project's cloud
	// resources.
	ServicesSyncSpec = "0 */15 * * * *"

	// PVEStateSyncSpec — every minute at :15 (Proxmox state sampler), clear of the charge at :30.
	PVEStateSyncSpec = "15 * * * * *"

	// SandboxStateSyncSpec — every minute at :10 (sandbox rows off the sandbox cluster), before the charge at :30.
	SandboxStateSyncSpec = "10 * * * * *"
	// SandboxTemplateAdoptSpec — every 5 minutes: built-in templates follow the prepull DaemonSet (imageAdoption).
	SandboxTemplateAdoptSpec = "0 */5 * * * *"
	// SandboxBuildSyncSpec — every minute at :40: finished template builds nobody polls are recorded.
	SandboxBuildSyncSpec = "40 * * * * *"
	// SandboxAutoPauseSpec — every minute at :05: autoPause sandboxes past their end are paused.
	SandboxAutoPauseSpec = "5 * * * * *"
	// SandboxRegistryPruneSpec — hourly at :17: unreferenced template images (registryPrune).
	SandboxRegistryPruneSpec = "0 17 * * * *"

	// FunctionReaperSpec — every 15 seconds: idle functions go down to their floor, and every function of a provider
	// that no longer offers them to zero. Its lock is held 10 s at least, below its period, so the next fire runs.
	FunctionReaperSpec = "*/15 * * * * *"
	// FunctionDeploySyncSpec — every minute at :20, after the sandbox read at :10 and before the charge at :30:
	// function records, cloud rows and the cluster are brought in line, so the charge reads rows that are true.
	FunctionDeploySyncSpec = "20 * * * * *"
	// FunctionFollowSpec — every 30 seconds at :25 and :55, clear of the deploy sync at :20 and the charge at :30: the
	// tags that functions follow are read, and a function whose tag moved is rolled out.
	FunctionFollowSpec = "25,55 * * * * *"

	// RegistryUsageSpec — every 5 minutes, at :50 of minute 4, 9, …: what each project has stored in the container
	// registry, which measures itself as often. The last run before the hour is read by the hourly charge.
	RegistryUsageSpec = "50 4/5 * * * *"

	// PVETaskPollSpec — every 20 seconds (Proxmox task log poller).
	PVETaskPollSpec = "*/20 * * * * *"

	// PVETrafficSpec — every minute at :45 (Proxmox public-NIC counters).
	PVETrafficSpec = "45 * * * * *"

	// ProjectDeletionSpec — every minute at :30 (project deletion): delete projects past their
	// deletion grace window (cascade cloud delete → remove the doc).
	ProjectDeletionSpec = "30 * * * * *"

	// DNSTokenCleanupSpec: every minute at :50, a maintenance job: test records a check of a DNS token left behind.
	DNSTokenCleanupSpec = "50 * * * * *"
)

// Job is a lock-guarded scheduled task.
type Job struct {
	Name       string // the distributed-lock name
	Spec       string // cron expression (seconds-first)
	AtMostFor  time.Duration
	AtLeastFor time.Duration
	Fn         func(ctx context.Context)
}

type Scheduler struct {
	c    *cron.Cron
	lock *lock.ShedLock
	// base is the parent of every run's context: Shutdown cancels it, so a job that is running when the process is
	// told to stop is told too.
	base   context.Context
	cancel context.CancelFunc
}

func New(l *lock.ShedLock) *Scheduler {
	base, cancel := context.WithCancel(context.Background())
	return &Scheduler{c: cron.New(cron.WithSeconds()), lock: l, base: base, cancel: cancel}
}

// Register schedules a job; each fire runs under its distributed lock (skipped on a fleet-mate).
func (s *Scheduler) Register(j Job) error {
	_, err := s.c.AddFunc(j.Spec, func() {
		_, _ = s.RunLocked(s.base, j.Name, j.AtMostFor, j.AtLeastFor, s.lock.Now(s.base), j.Fn)
	})
	return err
}

func (s *Scheduler) Start() { s.c.Start() }

// Stop stops the cron and cancels the runs in progress without waiting for them.
func (s *Scheduler) Stop() {
	s.c.Stop()
	s.cancel()
}

// Shutdown stops the cron, lets the runs in progress finish until ctx ends, then cancels what still runs and waits
// a little for it to return. It reports whether every run had ended.
func (s *Scheduler) Shutdown(ctx context.Context) bool {
	done := s.c.Stop().Done() // closed once no job function is running
	select {
	case <-done:
		s.cancel()
		return true
	case <-ctx.Done():
	}
	s.cancel()
	select {
	case <-done:
		return true
	case <-time.After(cancelWait):
		return false
	}
}

// cancelWait is how long Shutdown waits for a cancelled run to return.
var cancelWait = 10 * time.Second

// runTimeout is how long one run may take: the lock's ceiling less a margin. Past atMostFor the lock is anyone's,
// and a second pod starts the same job beside this one; a run that ends before it never shares its work.
func runTimeout(atMostFor time.Duration) time.Duration {
	margin := min(10*time.Second, atMostFor/10)
	return atMostFor - margin
}

// RunLocked acquires the job's distributed lock, runs fn iff acquired, then releases honouring
// atLeastFor. Returns whether fn ran. Exposed (with an injected `now`) so the lock guard is
// deterministically testable without the cron clock.
//
// fn gets a context of its own that ends at runTimeout(atMostFor), or with ctx: a job has to pass it to everything
// it waits on. A run that is cut off logs a warning with the job's name; the lock is released either way.
//
// fn runs panic-guarded: a panicking job must not take down the process (robfig/cron
// does not recover, so an unguarded panic in any job crashes the whole API pod) — it is
// logged with its stack and the lock is still released.
func (s *Scheduler) RunLocked(ctx context.Context, name string, atMostFor, atLeastFor time.Duration, now time.Time, fn func(ctx context.Context)) (bool, error) {
	ok, err := s.lock.Lock(ctx, name, atMostFor, now)
	if err != nil || !ok {
		return false, err
	}
	// The release must go through when the run's context is over: that is when it matters most.
	defer func() {
		_ = s.lock.Unlock(context.WithoutCancel(ctx), name, atLeastFor, now, s.lock.Now(context.WithoutCancel(ctx)))
	}()
	runCtx := ctx
	if atMostFor > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, runTimeout(atMostFor))
		defer cancel()
	}
	started := time.Now()
	runRecovered(runCtx, name, fn)
	switch {
	case ctx.Err() != nil:
		slog.Warn("scheduled job cancelled: the process is stopping", "job", name, "ran", time.Since(started).Round(time.Second))
	case runCtx.Err() != nil:
		slog.Warn("scheduled job hit its time limit and was cancelled; what it did not get to waits for its next run",
			"job", name, "limit", runTimeout(atMostFor), "atMostFor", atMostFor)
	}
	return true, nil
}

// runRecovered runs fn, converting a panic into an error log (job name + stack).
func runRecovered(ctx context.Context, name string, fn func(ctx context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("scheduled job panic", "job", name, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	fn(ctx)
}
