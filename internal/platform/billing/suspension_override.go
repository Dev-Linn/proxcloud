package billing

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// SuspensionPolicy is the policy that applies to a profile: its own when it overrides the platform's, else the
// platform's (global, nil when there is none). A malformed override is an error and no policy.
func SuspensionPolicy(global *pricing.BillingAutomaticSuspensionConfig, profile *BillingProfile) (*pricing.BillingAutomaticSuspensionConfig, error) {
	if !profile.OverwriteSuspension {
		return global, nil
	}
	return ParseSuspensionOverride(profile.SuspensionConfiguration)
}

// ParseSuspensionOverride is shared by the admin write and the job. Older consoles
// saved blank cut-offs as zero, indistinguishable from an intentional zero. Require
// a negative balance or positive days on profiles only. Zero is still a valid warning.
func ParseSuspensionOverride(raw json.RawMessage) (*pricing.BillingAutomaticSuspensionConfig, error) {
	var in struct {
		Enabled       *bool             `json:"enabled"`
		Type          string            `json:"type"`
		SuspendedAt   json.RawMessage   `json:"suspendedAt"`
		Notifications []json.RawMessage `json:"notifications"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Enabled == nil {
		return nil, errors.New("Provide a suspension configuration with enabled set to true or false")
	}
	cfg := &pricing.BillingAutomaticSuspensionConfig{Enabled: *in.Enabled, Type: in.Type}
	if !cfg.Enabled {
		return cfg, nil // explicit exemption from the platform policy
	}
	if cfg.Type != pricing.SuspensionTypeBalance && cfg.Type != pricing.SuspensionTypeDueDate {
		return nil, errors.New("Choose BALANCE or DUE_DATE for the suspension override")
	}
	cutoff, err := overrideLimit(cfg.Type, in.SuspendedAt, true)
	if err != nil {
		return nil, fmt.Errorf("Suspend at: %w", err)
	}
	cfg.SuspendedAt = &cutoff
	for i, row := range in.Notifications {
		warning, err := overrideLimit(cfg.Type, row, false)
		if err != nil {
			return nil, fmt.Errorf("Warning threshold %d: %w", i+1, err)
		}
		cfg.Notifications = append(cfg.Notifications, warning)
	}
	return cfg, nil
}

func overrideLimit(mode string, raw json.RawMessage, cutoff bool) (pricing.SuspensionLimit, error) {
	var limit struct {
		Balance *decimal.Decimal `json:"balance"`
		Days    *int             `json:"days"`
	}
	err := json.Unmarshal(raw, &limit)
	if mode == pricing.SuspensionTypeBalance {
		if err != nil || limit.Balance == nil {
			return pricing.SuspensionLimit{}, errors.New("enter a balance amount")
		}
		if cutoff && !limit.Balance.IsNegative() {
			return pricing.SuspensionLimit{}, errors.New("enter a balance below zero")
		}
		return pricing.SuspensionLimit{Balance: limit.Balance}, nil
	}
	if err != nil || limit.Days == nil || *limit.Days < 0 || (cutoff && *limit.Days == 0) {
		if cutoff {
			return pricing.SuspensionLimit{}, errors.New("enter a positive whole number of days")
		}
		return pricing.SuspensionLimit{}, errors.New("enter a whole number of days, zero or more")
	}
	return pricing.SuspensionLimit{Days: *limit.Days}, nil
}
