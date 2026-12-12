package battery

import (
	"encoding/json"
	"fmt"
)

// LimitSource says who (if anyone) is keeping the battery below 100%.
type LimitSource string

const (
	// SourceNoglass: noglass's backend (batt) enforces an SMC charge cap.
	SourceNoglass LimitSource = "noglass"
	// SourceMacOSChargeLimit: the macOS 26 built-in Charge Limit setting.
	SourceMacOSChargeLimit LimitSource = "macos-charge-limit"
	// SourceMacOSPolicy: another powerd charging policy (e.g. Optimized
	// Battery Charging). Temporary by design; it still tops up to 100%.
	SourceMacOSPolicy LimitSource = "macos-policy"
	// SourceObserved: no configured limit was found, but telemetry shows the
	// battery is being held below full on AC (cause unknown, usually
	// Optimized Battery Charging).
	SourceObserved LimitSource = "observed"
	// SourceNone: nothing keeps the battery from sitting at 100%.
	SourceNone LimitSource = "none"
)

// observedHoldMaxPct is the highest state of charge still treated as "held":
// a battery parked at a cap sits well below 100%, while a full battery on AC
// (not charging) reads 96-100%.
const observedHoldMaxPct = 95

// LimitStatus is the effective charge-limit state derived from real telemetry.
// It is the single classification shared by doctor, status, fleet, the TUI
// and the serve dashboard (which reads it as battery.effective_limit).
type LimitStatus struct {
	Source LimitSource `json:"source"`
	Pct    int         `json:"pct,omitempty"`    // cap (or observed holding level); 0 for SourceNone
	Reason string      `json:"reason,omitempty"` // powerd policy reason for macOS sources
	Label  string      `json:"label"`            // Short(), for UIs that cannot call Go
}

// EffectiveLimit classifies who limits charging, preferring configured caps
// (batt, then macOS policies) over what the gas gauge merely shows.
func (i Info) EffectiveLimit() LimitStatus {
	l := i.classifyLimit()
	l.Label = l.Short()
	return l
}

// MarshalJSON adds the derived effective_limit to every serialized Info
// (status --json, the agent API, fleet and serve), so no consumer has to
// re-derive it from the raw fields.
func (i Info) MarshalJSON() ([]byte, error) {
	type raw Info
	return json.Marshal(struct {
		raw
		EffectiveLimit LimitStatus `json:"effective_limit"`
	}{raw(i), i.EffectiveLimit()})
}

func (i Info) classifyLimit() LimitStatus {
	switch {
	case i.ChargeLimitPct > 0 && i.ChargeLimitPct < 100:
		return LimitStatus{Source: SourceNoglass, Pct: i.ChargeLimitPct}
	case i.OSChargeLimitPct > 0 && i.OSChargeLimitPct < 100:
		src := SourceMacOSPolicy
		if i.OSChargeLimitReason == ReasonManualChargeLimit {
			src = SourceMacOSChargeLimit
		}
		return LimitStatus{Source: src, Pct: i.OSChargeLimitPct, Reason: i.OSChargeLimitReason}
	case i.isHeldOnAC():
		return LimitStatus{Source: SourceObserved, Pct: i.Percent}
	}
	return LimitStatus{Source: SourceNone}
}

// isHeldOnAC reports whether the battery sits below full on external power
// without charging, i.e. something is holding it there.
func (i Info) isHeldOnAC() bool {
	if !i.ExternalConnected || i.IsCharging {
		return false
	}
	if i.Percent <= 0 || i.Percent > observedHoldMaxPct {
		return false
	}
	return i.DailyMaxSoc == 0 || i.DailyMaxSoc <= observedHoldMaxPct
}

// String renders the limit for human-readable status lines.
func (l LimitStatus) String() string {
	switch l.Source {
	case SourceNoglass:
		return fmt.Sprintf("%d%% (noglass/batt)", l.Pct)
	case SourceMacOSChargeLimit:
		return fmt.Sprintf("%d%% (macOS Charge Limit, not noglass)", l.Pct)
	case SourceMacOSPolicy:
		return fmt.Sprintf("%d%% (temporary macOS policy %s)", l.Pct, l.Reason)
	case SourceObserved:
		return fmt.Sprintf("none configured; holding at %d%% on AC (likely Optimized Battery Charging)", l.Pct)
	}
	return "NONE"
}

// Short is a compact label for fleet tables. "no cap" only when nothing
// holds the battery; macOS sources are named so they are not mistaken for
// a noglass cap.
func (l LimitStatus) Short() string {
	switch l.Source {
	case SourceNoglass:
		return fmt.Sprintf("cap %d%%", l.Pct)
	case SourceMacOSChargeLimit:
		return fmt.Sprintf("cap %d%% macOS", l.Pct)
	case SourceMacOSPolicy:
		return fmt.Sprintf("held %d%% macOS", l.Pct)
	case SourceObserved:
		return fmt.Sprintf("held %d%%", l.Pct)
	}
	return "no cap"
}
