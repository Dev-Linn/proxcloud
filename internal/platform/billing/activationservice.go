package billing

// activationservice.go implements the activation service (billing/activation): the DIRECT
// activate/suspend/resume orchestration driven by /api/v1/admin billing-profile status
// transitions and the public /admin-api/v1 endpoints (the dunning/auto flows stay in
// SuspensionJob). Cross-aggregate legs (org memberships + project enable/bootstrap) are
// injected from cmd/api since org/project sit above billing in the import graph.

import (
	"context"
	"log/slog"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

type ActivationService struct {
	repo     *Repo
	log      *slog.Logger
	audit    *audit.Service
	clouds   CloudSuspender // nil-safe: live PVE suspend/resume + project status flips
	notifier Notifier       // nil-safe: suspension/resume customer emails
	// activateProjects enables + bootstraps every non-ENABLED project of the profile with the
	// owning org's memberships. Best-effort (per-project errors are swallowed).
	//
	// EXTRACTION SEAM: org/project ownership stays in proxcloud, so this becomes a billing→proxcloud
	// callback (POST /internal/v1/billing-profiles/{id}/activate-projects). Already wire-ready:
	// context-first, profile id only.
	activateProjects func(ctx context.Context, bpID string) error
	loginURL         string // ApplicationUrlHolder.getUiBaseUrl — the {{loginUrl}} mail var
}

func NewActivationService(repo *Repo, a *audit.Service, log *slog.Logger) *ActivationService {
	if log == nil {
		log = slog.Default()
	}
	return &ActivationService{repo: repo, audit: a, log: log}
}

func (s *ActivationService) SetClouds(c CloudSuspender) { s.clouds = c }
func (s *ActivationService) SetNotifier(n Notifier)     { s.notifier = n }
func (s *ActivationService) SetLoginURL(u string)       { s.loginURL = u }

// NotifyValidation is the customer mail sent when a
// billing-profile validation flips to APPROVED (message key "billing_profile_validated";
// businessName is injected by the mail service when absent from vars). Best-effort.
func (s *ActivationService) NotifyValidation(ctx context.Context, bp *BillingProfile) {
	notify(ctx, s.notifier, "billing_profile_validated", bp, map[string]any{
		"fullName": profileFullName(bp), "email": bp.Email, "loginUrl": s.loginURL,
	})
}
func (s *ActivationService) SetActivateProjects(f func(ctx context.Context, bpID string) error) {
	s.activateProjects = f
}

// systemEvent emits a SYSTEM BILLING_PROFILE audit event.
func (s *ActivationService) systemEvent(action string, bp *BillingProfile, source string) {
	if s.audit == nil {
		return
	}
	ev := audit.SystemEvent()
	ev.Action = action
	ev.ResourceType = "BILLING_PROFILE"
	ev.ResourceID = bp.ID
	ev.ResourceDisplayName = bp.Email
	ev.ResourceMetadata = map[string]any{"source": source}
	ev.Outcome = audit.OutcomeSuccess
	s.audit.LogAsync(ev)
}

// Activate completes the activation constraint: only a NEW profile activates, and only when
// the auto-activation flow permits (ADMIN/ADMIN_API sources always may). Stamps the passed
// constraint + ACTIVE + activatedAt, then the activation side effects: affiliate sign-up
// bonus, configured provisioning promotional credits, and project enable+bootstrap.
func (s *ActivationService) Activate(ctx context.Context, bp *BillingProfile, source string) error {
	if bp.Status != StatusNew {
		return nil
	}
	if ok, err := s.repo.mayActivate(ctx, bp, source); err != nil || !ok {
		return err
	}
	now := time.Now().UTC()
	// Only one activation of a profile mints its credits. Two that both read NEW (a deposit callback
	// and an operator, two callbacks) both got here and both minted the sign-up bonus and the
	// provisioning credits. The NEW→ACTIVE write is conditional, and the loser stops.
	won, err := s.repo.claimActivation(ctx, bp.ID, now)
	if err != nil {
		return err
	}
	if !won {
		return nil
	}
	if bp.ActivationConstraints == nil {
		bp.ActivationConstraints = []ActivationConstraintPassed{}
	}
	bp.ActivationConstraints = append(bp.ActivationConstraints, ActivationConstraintPassed{Source: source, PassedAt: &now})
	bp.Status = StatusActive
	bp.ActivatedAt = &now
	// The currency comes with the billing details. An operator can activate a profile that has none, and every bill read
	// then failed on the blank currency: such a profile bills in the base currency, as saving details would have set.
	filled := []BillingProfile{*bp}
	s.repo.fillCurrency(ctx, filled)
	bp.Currency = filled[0].Currency
	if err := s.repo.setFields(ctx, bp, pgdoc.M{"activationConstraints": bp.ActivationConstraints}); err != nil {
		return err
	}
	s.log.Info("billing profile activated", "id", bp.ID, "source", source)
	s.systemEvent("ACTIVATE", bp, source)
	s.repo.afterActivation(ctx, bp)
	if s.activateProjects != nil {
		if err := s.activateProjects(ctx, bp.ID); err != nil {
			// bootstrap runs per-project in isolation — never fail the activation.
			s.log.Error("activate: project bootstrap", "billingProfile", bp.ID, "err", err)
		}
	}
	return nil
}

// Suspend suspends the profile: SUSPENDED + save FIRST, so a member opening a project the walk has just disabled cannot lift
// it, then the cloud leg (suspendClouds says what happens when it fails), the customer email and the SYSTEM audit.
func (s *ActivationService) Suspend(ctx context.Context, bp *BillingProfile, source string) error {
	bp.Status = StatusSuspended
	if err := s.repo.setFields(ctx, bp, pgdoc.M{"status": bp.Status}); err != nil {
		return err
	}
	// The walk outlives the request: the status is saved, so stopping halfway only leaves work for the next pass.
	suspendClouds(context.WithoutCancel(ctx), s.repo, s.clouds, bp.ID, s.log)
	balance := s.currentBalance(ctx, bp.ID)
	currency, _ := s.repo.BaseCurrency(ctx)
	notify(ctx, s.notifier, "notify_customer_is_suspended", bp, map[string]any{
		"fullName": profileFullName(bp), "balance": balance.StringFixed(2), "currency": currency,
	})
	s.log.Info("suspended billing profile", "id", bp.ID, "source", source)
	s.systemEvent(audit.ActionSuspend, bp, source)
	return nil
}

// Unsuspend resumes the profile: ACTIVE + save + audit first, then the live cloud
// resume (resumeClouds says what happens when it fails) and the customer email.
func (s *ActivationService) Unsuspend(ctx context.Context, bp *BillingProfile, source string) error {
	bp.Status = StatusActive
	if err := s.repo.setFields(ctx, bp, pgdoc.M{"status": bp.Status}); err != nil {
		return err
	}
	s.log.Info("resumed billing profile", "id", bp.ID, "source", source)
	s.systemEvent(audit.ActionUnsuspend, bp, source)
	resumeClouds(ctx, s.clouds, bp.ID, s.log)
	balance := s.currentBalance(ctx, bp.ID)
	currency, _ := s.repo.BaseCurrency(ctx)
	_ = balance // the resume mail renders balance too
	notify(ctx, s.notifier, "notify_customer_is_resumed", bp, map[string]any{
		"fullName": profileFullName(bp), "balance": balance.StringFixed(2), "currency": currency,
	})
	return nil
}

// MarkKycVerificationsAsVerified is the ADMIN "mark KYC
// verified" leg of the status transition: every verification flips verified+verifiedAt.
func (s *ActivationService) MarkKycVerificationsAsVerified(ctx context.Context, bp *BillingProfile) error {
	if len(bp.Verifications) == 0 {
		return nil
	}
	now := time.Now().UTC()
	for i := range bp.Verifications {
		if v, ok := bp.Verifications[i].(map[string]any); ok {
			v["verified"] = true
			v["verifiedAt"] = now
			bp.Verifications[i] = v
		}
	}
	return s.repo.setFields(ctx, bp, pgdoc.M{"verifications": bp.Verifications})
}

// SuspendProcessIfExists marks a suspension process if one exists: an IN_PROGRESS dunning
// process (if any) is marked SUSPENDED so the auto flow doesn't re-drive a profile an admin
// already suspended.
func (s *ActivationService) SuspendProcessIfExists(ctx context.Context, bp *BillingProfile, source string) error {
	proc, err := s.repo.FindFirstSuspensionByStatus(ctx, bp.ID, SuspensionInProgress)
	if err != nil || proc == nil {
		return err
	}
	proc.Status = SuspensionSuspended
	if err := s.repo.SaveSuspensionProcess(ctx, proc); err != nil {
		return err
	}
	s.systemEvent(audit.ActionSuspend, bp, source)
	return nil
}

// ResolveSuspensionIfExists resolves a suspension if one exists: a SUSPENDED process resolves.
func (s *ActivationService) ResolveSuspensionIfExists(ctx context.Context, bp *BillingProfile, source string) error {
	proc, err := s.repo.FindFirstSuspensionByStatus(ctx, bp.ID, SuspensionSuspended)
	if err != nil || proc == nil {
		return err
	}
	proc.Status = SuspensionResolved
	if err := s.repo.SaveSuspensionProcess(ctx, proc); err != nil {
		return err
	}
	s.systemEvent(audit.ActionUnsuspend, bp, source)
	return nil
}

func (s *ActivationService) currentBalance(ctx context.Context, bpID string) decimal.Decimal {
	b, err := NewBalanceService(s.repo).CurrentBalance(ctx, bpID, time.Now().UTC())
	if err != nil {
		return decimal.Zero
	}
	return b
}
