package runtimesettings

import (
	"errors"
	"net/netip"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/jobs"
	"github.com/yakisoba0728/PgBase/internal/validation"
)

// invalidSetting stays ErrInvalid while naming the rejected settings path.
func invalidSetting(path string) error {
	return errors.Join(ErrInvalid, &validation.Error{Details: []validation.Detail{{Field: path, Code: "invalid"}}})
}

// Existing schedules may carry a legacy timezone. Require an explicit
// location only when the operator changes the schedule or its timezone.
func validateUpdate(v Settings, previous Backups) error {
	if err := validate(v); err != nil {
		return err
	}
	if v.Backups.Schedule == previous.Schedule && v.Backups.Timezone == previous.Timezone {
		return nil
	}
	if err := jobs.ValidateExplicitScheduleLocation(v.Backups.Schedule, v.Backups.Timezone); err != nil {
		return invalidSetting("backups")
	}
	return nil
}

func validate(v Settings) error {
	if err := validateStored(v); err != nil {
		return err
	}
	if _, err := jobs.ParseScheduleInLocation(v.Backups.Schedule, v.Backups.Timezone); err != nil {
		return invalidSetting("backups")
	}
	for _, rule := range v.RateLimits.Rules {
		if !validAPIRateLabel(rule.Label) {
			return invalidSetting("rateLimits.rules")
		}
	}
	return nil
}

// Reload accepts legacy schedule and label syntax so an operator can
// inspect and repair it. Structural limits apply to every stored document.
func validateStored(v Settings) error {
	batch := v.Batch
	if batch.MaxRequests < 1 || batch.MaxRequests > 100 ||
		batch.MaxBodyBytes < 1024 || batch.MaxBodyBytes > MaximumBatchBodyBytes ||
		batch.TimeoutMS < 100 || batch.TimeoutMS > 300000 {
		return invalidSetting("batch")
	}
	logs := v.Logs
	if logs.RetentionDays < 1 || logs.RetentionDays > 3650 ||
		(logs.Level != "debug" && logs.Level != "info" && logs.Level != "warn" && logs.Level != "error") {
		return invalidSetting("logs")
	}
	backups := v.Backups
	if backups.Keep < 0 || backups.Keep > 10000 ||
		strings.TrimSpace(backups.Timezone) == "" || strings.TrimSpace(backups.Schedule) == "" {
		return invalidSetting("backups")
	}
	switch v.Application.Theme {
	case "system", "light", "dark":
	default:
		return invalidSetting("application.theme")
	}
	if err := validateRateLimits(v.RateLimits); err != nil {
		return err
	}
	for _, raw := range v.Proxy.TrustedProxyCIDRs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p != p.Masked() || p.Bits() == 0 {
			return invalidSetting("proxy.trustedProxyCIDRs")
		}
	}
	return nil
}

func validFailureLimit(limit int) bool {
	return limit >= 1 && limit <= 10000
}

func validAuthLimits(account, network, window, block int) bool {
	return validFailureLimit(account) && validFailureLimit(network) &&
		window >= 1 && window <= 86400 && block >= 1 && block <= 604800
}

func validateRateLimits(limits RateLimits) error {
	admin, user := limits.Admin, limits.User
	if !validAuthLimits(admin.AccountMaxFailures, admin.NetworkMaxFailures, admin.WindowSeconds, admin.BlockSeconds) ||
		!validAuthLimits(user.AccountMaxFailures, user.NetworkMaxFailures, user.WindowSeconds, user.BlockSeconds) ||
		!validFailureLimit(user.RegistrationNetworkMaxFailures) ||
		len(limits.Rules) > 100 || len(limits.ExcludedIPs) > 100 {
		return invalidSetting("rateLimits")
	}
	type ruleKey struct{ label, audience string }
	seen := make(map[ruleKey]bool, len(limits.Rules))
	for _, rule := range limits.Rules {
		key := ruleKey{rule.Label, rule.Audience}
		if !validRateLabelLength(rule.Label) || seen[key] ||
			(rule.Audience != "" && rule.Audience != "@guest" && rule.Audience != "@auth") ||
			rule.Duration < 1 || rule.Duration > 86400 || rule.MaxRequests < 1 || rule.MaxRequests > 100000 {
			return invalidSetting("rateLimits.rules")
		}
		seen[key] = true
	}
	for _, raw := range limits.ExcludedIPs {
		if _, err := netip.ParsePrefix(raw); err == nil {
			continue
		}
		if _, err := netip.ParseAddr(raw); err != nil {
			return invalidSetting("rateLimits.excludedIPs")
		}
	}
	return nil
}
