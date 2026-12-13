package doctor

import (
	"context"
	"fmt"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/power"
	"github.com/vaclavik-xyz/noglass/internal/sysinfo"
	"github.com/vaclavik-xyz/noglass/internal/system"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
)

type Severity string

const (
	Pass Severity = "PASS"
	Warn Severity = "WARN"
	Fail Severity = "FAIL"
)

// Check is a single survivability audit result.
type Check struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	Status   Severity `json:"status"`
	Summary  string   `json:"summary"`
	Fix      string   `json:"fix,omitempty"`
}

// Report aggregates all survivability checks for a node.
type Report struct {
	Hostname string  `json:"hostname"`
	Model    string  `json:"model"`
	MacOS    string  `json:"macos"`
	Checks   []Check `json:"checks"`
	Passed   int     `json:"passed"`
	Warned   int     `json:"warned"`
	Failed   int     `json:"failed"`
}

// Snapshot groups all inspected subsystem states so Evaluate is pure and easily testable.
type Snapshot struct {
	Host      sysinfo.Info
	Power     power.State
	Battery   battery.Info
	Tailscale tailscale.Status
	System    system.State
	// BatteryTrend summarises the agent's daily battery log (nil = unreadable).
	BatteryTrend *history.Trend
	// ChargeLimitTarget is the profile's battery.charge_limit (0 = no profile
	// target known; doctor then only judges the cap against the safe range).
	ChargeLimitTarget int
}

// Options carries profile expectations the live host is compared against.
type Options struct {
	ChargeLimitTarget  int
	BatteryHistoryPath string // default history.DefaultPath
}

// Run collects live host telemetry and evaluates headless survivability.
func Run(ctx context.Context, r execx.Runner, opts Options) Report {
	pwr, _ := power.Inspect(ctx, r)
	snap := Snapshot{
		Host:      sysinfo.Collect(ctx, r),
		Power:     pwr,
		Battery:   battery.Inspect(ctx, r),
		Tailscale: tailscale.Inspect(ctx, r),
		System:    system.Inspect(ctx, r),

		ChargeLimitTarget: opts.ChargeLimitTarget,
	}
	if snap.Battery.Present {
		path := opts.BatteryHistoryPath
		if path == "" {
			path = history.DefaultPath
		}
		if recs, err := history.Load(path); err == nil {
			tr := history.ComputeTrend(recs, time.Now())
			snap.BatteryTrend = &tr
		}
	}
	return Evaluate(snap)
}

// Evaluate runs all survivability checks against a Snapshot.
func Evaluate(s Snapshot) Report {
	rep := Report{
		Hostname: s.Host.Hostname,
		Model:    s.Host.Model,
		MacOS:    fmt.Sprintf("%s (%s)", s.Host.MacOSVersion, s.Host.Arch),
	}

	add := func(c Check) {
		rep.Checks = append(rep.Checks, c)
		switch c.Status {
		case Pass:
			rep.Passed++
		case Warn:
			rep.Warned++
		case Fail:
			rep.Failed++
		}
	}

	// 1. Power: system sleep disabled
	if v, ok := s.Power.AC["sleep"]; ok && v == 0 {
		add(Check{
			ID:       "power.sleep",
			Category: "Power",
			Status:   Pass,
			Summary:  "AC system sleep is disabled (sleep=0)",
		})
	} else {
		add(Check{
			ID:       "power.sleep",
			Category: "Power",
			Status:   Fail,
			Summary:  fmt.Sprintf("AC system sleep is enabled (sleep=%d); node may become unreachable", s.Power.AC["sleep"]),
			Fix:      "sudo pmset -a sleep 0 disksleep 0 displaysleep 0",
		})
	}

	// 2. Power: autorestart after power failure. MacBooks do not expose the
	// autorestart setting at all (absent from `pmset -g`/`pmset -g cap`): the
	// battery bridges a power cut, so the node never loses power abruptly.
	if _, ok := s.Power.AC["autorestart"]; !ok && s.Battery.Present {
		add(Check{
			ID:       "power.autorestart",
			Category: "Power",
			Status:   Pass,
			Summary:  "Auto-restart not supported on MacBooks; the battery bridges power outages",
		})
	} else if v, ok := s.Power.AC["autorestart"]; ok && v == 1 {
		add(Check{
			ID:       "power.autorestart",
			Category: "Power",
			Status:   Pass,
			Summary:  "Auto-restart after power failure is enabled (autorestart=1)",
		})
	} else {
		add(Check{
			ID:       "power.autorestart",
			Category: "Power",
			Status:   Fail,
			Summary:  "Auto-restart after power failure is OFF (autorestart=0); node will stay dead after outage",
			Fix:      "sudo pmset -a autorestart 1",
		})
	}

	// 3. Power: lid-closed sleep / caffeinate daemon
	if s.Battery.Present {
		if s.Power.SleepDisabled || s.Power.CaffeinateRunning {
			add(Check{
				ID:       "power.clamshell",
				Category: "Power",
				Status:   Pass,
				Summary:  fmt.Sprintf("MacBook sleep guard active (SleepDisabled=%v, caffeinate=%v)", s.Power.SleepDisabled, s.Power.CaffeinateRunning),
			})
		} else {
			add(Check{
				ID:       "power.clamshell",
				Category: "Power",
				Status:   Warn,
				Summary:  "MacBook has neither SleepDisabled=1 nor noglass caffeinate LaunchDaemon running",
				Fix:      "sudo noglass apply -f profiles/base-slabtop.yaml",
			})
		}
	} else if s.Power.CaffeinateRunning {
		add(Check{
			ID:       "power.caffeinate",
			Category: "Power",
			Status:   Pass,
			Summary:  "noglass caffeinate LaunchDaemon is running",
		})
	}

	// 4. Battery: SMC charge limit & cell health (MacBooks only)
	if s.Battery.Present {
		add(evaluateChargeLimit(s.Battery, s.ChargeLimitTarget))
		if s.BatteryTrend != nil {
			add(evaluateBatteryHistory(*s.BatteryTrend))
		}

		if s.Battery.HealthPercent > 0 && s.Battery.HealthPercent < 70 {
			add(Check{
				ID:       "battery.health",
				Category: "Battery",
				Status:   Warn,
				Summary:  fmt.Sprintf("Battery health is degraded (%.1f%%, %d cycles); inspect for swelling", s.Battery.HealthPercent, s.Battery.CycleCount),
			})
		} else if s.Battery.HealthPercent > 0 {
			add(Check{
				ID:       "battery.health",
				Category: "Battery",
				Status:   Pass,
				Summary:  fmt.Sprintf("Battery health %.1f%% (%d cycles, %d%% charge, %s)", s.Battery.HealthPercent, s.Battery.CycleCount, s.Battery.Percent, s.Battery.PowerSource),
			})
		}
	}

	// 5. Tailscale: pre-login system LaunchDaemon vs GUI app
	switch {
	case s.Tailscale.SystemDaemon && s.Tailscale.Online && s.Tailscale.DaemonKeepAlive:
		add(Check{
			ID:       "network.tailscale",
			Category: "Network",
			Status:   Pass,
			Summary:  fmt.Sprintf("tailscaled system LaunchDaemon online (%s, KeepAlive=true)", s.Tailscale.DNSName),
		})
	case s.Tailscale.SystemDaemon && s.Tailscale.DaemonPlistUnreadable:
		add(Check{
			ID:       "network.tailscale",
			Category: "Network",
			Status:   Warn,
			Summary:  fmt.Sprintf("tailscaled LaunchDaemon installed (online=%v), but %s is not readable without root, so KeepAlive cannot be verified", s.Tailscale.Online, s.Tailscale.DaemonPlistPath),
			Fix:      "sudo noglass apply -f ~/.config/noglass/profile.yaml (sets the plist to mode 0644)",
		})
	case s.Tailscale.SystemDaemon && !s.Tailscale.DaemonKeepAlive:
		add(Check{
			ID:       "network.tailscale",
			Category: "Network",
			Status:   Warn,
			Summary:  fmt.Sprintf("tailscaled LaunchDaemon installed (%s) but missing KeepAlive=true", s.Tailscale.DaemonPlistPath),
			Fix:      "sudo noglass apply -f profiles/base-slabtop.yaml",
		})
	case s.Tailscale.GUIAppPresent && !s.Tailscale.SystemDaemon:
		add(Check{
			ID:       "network.tailscale",
			Category: "Network",
			Status:   Fail,
			Summary:  "Only Tailscale GUI app detected — VPN will NOT come up after reboot before desktop login",
			Fix:      "brew install tailscale && sudo tailscaled install-system-daemon && sudo tailscale up --ssh",
		})
	default:
		add(Check{
			ID:       "network.tailscale",
			Category: "Network",
			Status:   Warn,
			Summary:  "Tailscale system daemon not configured",
			Fix:      "brew install tailscale && sudo tailscaled install-system-daemon && sudo tailscale up --authkey=<key> --ssh",
		})
	}

	// 6. FileVault vs remote reboot survivability
	if s.Host.FileVaultEnabled != nil {
		if !*s.Host.FileVaultEnabled {
			add(Check{
				ID:       "security.filevault",
				Category: "Boot",
				Status:   Pass,
				Summary:  "FileVault is Off — unattended cold reboots reach OS and tailscaled automatically",
			})
		} else if s.Host.TahoePrebootSSH {
			add(Check{
				ID:       "security.filevault",
				Category: "Boot",
				Status:   Warn,
				Summary:  "FileVault is On (macOS 26+ Apple Silicon supports pre-boot LAN SSH unlock; keep a LAN Tailscale subnet router or use `fdesetup authrestart`)",
				Fix:      "Ensure Remote Login is On and a LAN Tailscale subnet router can reach this host for pre-boot SSH unlock",
			})
		} else {
			add(Check{
				ID:       "security.filevault",
				Category: "Boot",
				Status:   Fail,
				Summary:  "FileVault is On on pre-Tahoe macOS — cold power cut will trap node at pre-boot password prompt without network",
				Fix:      "Use `sudo fdesetup authrestart` for planned reboots, upgrade to macOS 26+, or disable FileVault if physically secured",
			})
		}
	}

	// 7. SSH Remote Login & hardening
	if s.System.RemoteLoginEnabled {
		if s.System.SSHDropInPresent {
			add(Check{
				ID:       "ssh.remote_login",
				Category: "SSH",
				Status:   Pass,
				Summary:  "Remote Login (sshd) enabled with noglass hardening drop-in",
			})
		} else {
			add(Check{
				ID:       "ssh.remote_login",
				Category: "SSH",
				Status:   Warn,
				Summary:  "Remote Login (sshd) enabled, but noglass sshd hardening drop-in is not installed",
				Fix:      "sudo noglass apply -f profiles/base-slabtop.yaml",
			})
		}
	} else {
		add(Check{
			ID:       "ssh.remote_login",
			Category: "SSH",
			Status:   Fail,
			Summary:  "Remote Login (SSH) is disabled",
			Fix:      "sudo systemsetup -setremotelogin on",
		})
	}

	// 8. Screen Sharing TCC grants. Only checked when Screen Sharing is
	// enabled: launchctl/kickstart can turn the daemon on but cannot grant the
	// agent Screen Recording + Accessibility (macOS 12.1+, SIP protects
	// TCC.db), so viewers log in and are then told sharing is disabled.
	if ss := s.System.ScreenSharing; ss.Enabled {
		switch {
		case ss.Capture == system.TCCGranted && ss.Control == system.TCCGranted:
			add(Check{
				ID:       "remote.screen_sharing",
				Category: "Remote",
				Status:   Pass,
				Summary:  "Screen Sharing enabled and its agent has Screen Recording + Accessibility grants",
			})
		case ss.Capture == system.TCCUnknown || ss.Control == system.TCCUnknown:
			add(Check{
				ID:       "remote.screen_sharing",
				Category: "Remote",
				Status:   Warn,
				Summary:  "Screen Sharing enabled, but its TCC grants could not be read (system TCC.db needs Full Disk Access)",
				Fix:      "Run noglass doctor over SSH with Remote Login's \"Allow full disk access for remote users\" on",
			})
		default:
			add(Check{
				ID:       "remote.screen_sharing",
				Category: "Remote",
				Status:   Fail,
				Summary:  "Screen Sharing enabled, but its agent lacks Screen Recording/Accessibility grants; viewers log in and then get \"Screen Sharing is disabled\"",
				Fix:      "Once at a console (HDMI display + keyboard): System Settings > General > Sharing > turn Remote Management (or Screen Sharing) off and on, allow Observe + Control. Cannot be fixed over SSH: macOS 12.1+ ignores kickstart for this and SIP blocks TCC.db writes.",
			})
		}
	}

	// 9. Disk SMART & free space (crucial for salvaged MacBooks)
	switch {
	case s.Host.Disk.SMARTStatus == "Failing":
		add(Check{
			ID:       "storage.smart",
			Category: "Storage",
			Status:   Fail,
			Summary:  "NVMe SMART status is FAILING — back up and retire this board",
		})
	case s.Host.Disk.PercentageUsed != nil && *s.Host.Disk.PercentageUsed >= 80:
		add(Check{
			ID:       "storage.smart",
			Category: "Storage",
			Status:   Warn,
			Summary:  fmt.Sprintf("NVMe SSD wear is high (%d%% lifetime used, free %s)", *s.Host.Disk.PercentageUsed, s.Host.Disk.RootFreeGB),
		})
	case s.Host.Disk.SMARTStatus == "Verified":
		extra := ""
		if s.Host.Disk.PercentageUsed != nil {
			extra = fmt.Sprintf(", wear %d%%", *s.Host.Disk.PercentageUsed)
		}
		add(Check{
			ID:       "storage.smart",
			Category: "Storage",
			Status:   Pass,
			Summary:  fmt.Sprintf("SSD SMART Verified (free %s%s)", s.Host.Disk.RootFreeGB, extra),
		})
	default:
		add(Check{
			ID:       "storage.smart",
			Category: "Storage",
			Status:   Warn,
			Summary:  fmt.Sprintf("Could not read full NVMe SMART wear (free %s)", s.Host.Disk.RootFreeGB),
			Fix:      "brew install smartmontools",
		})
	}

	return rep
}

// maxSafeChargeLimit is the highest cap doctor accepts without a profile
// target; above it the cells spend most of their life near full charge.
const maxSafeChargeLimit = 85

// evaluateChargeLimit judges the battery.charge_limit check from what the
// host actually does, not from whether batt happens to be installed:
//   - PASS: noglass (batt) enforces the profile target; with no profile
//     target, any configured cap (batt or macOS Charge Limit) within the safe
//     range.
//   - WARN: a cap exists but, against a profile target, noglass does not own
//     it or it differs from the target (macOS built-in Charge Limit, Optimized Battery Charging, or a
//     battery observed holding below full on AC); the summary names the number.
//   - FAIL: nothing keeps the battery away from 100%.
func evaluateChargeLimit(b battery.Info, target int) Check {
	c := Check{ID: "battery.charge_limit", Category: "Battery"}
	lim := b.EffectiveLimit()

	setFix := "sudo noglass battery limit 70"
	installFix := "brew install batt && sudo brew services start batt && " + setFix
	if target > 0 {
		setFix = fmt.Sprintf("sudo noglass battery limit %d", target)
		installFix = "brew install batt && sudo brew services start batt && " + setFix
	}
	targetNote := ""
	if target > 0 {
		targetNote = fmt.Sprintf("; profile target is %d%%", target)
	}

	switch lim.Source {
	case battery.SourceNoglass:
		switch {
		case target > 0 && lim.Pct == target:
			c.Status = Pass
			c.Summary = fmt.Sprintf("Charge limit enforced at %d%% via %s (matches profile)", lim.Pct, b.LimiterBackend)
		case target > 0:
			c.Status = Warn
			c.Summary = fmt.Sprintf("Charge limit enforced at %d%% via %s, but profile target is %d%%", lim.Pct, b.LimiterBackend, target)
			c.Fix = setFix
		case lim.Pct <= maxSafeChargeLimit:
			c.Status = Pass
			c.Summary = fmt.Sprintf("Charge limit enforced at %d%% via %s (prevents 24/7 swelling)", lim.Pct, b.LimiterBackend)
		default:
			c.Status = Warn
			c.Summary = fmt.Sprintf("Charge limit is high (%d%% via %s); 60-70%% is recommended for 24/7 plugged-in MacBooks", lim.Pct, b.LimiterBackend)
			c.Fix = setFix
		}
	case battery.SourceMacOSChargeLimit:
		// With a profile target this is WARN even when the numbers match:
		// noglass does not own the setting (anyone can switch it off in
		// System Settings) and apply would still fail without batt.
		if target == 0 && lim.Pct <= maxSafeChargeLimit {
			c.Status = Pass
			c.Summary = fmt.Sprintf("Charge limit enforced at %d%% by the macOS built-in Charge Limit (not noglass)", lim.Pct)
		} else {
			c.Status = Warn
			c.Summary = fmt.Sprintf("Charge limit enforced at %d%% by the macOS built-in Charge Limit, not noglass%s", lim.Pct, targetNote)
			c.Fix = installFix
		}
	case battery.SourceMacOSPolicy:
		c.Status = Warn
		c.Summary = fmt.Sprintf("Battery held at %d%% by a temporary macOS charging policy (%s), not a configured limit; it will still charge to 100%%%s", lim.Pct, lim.Reason, targetNote)
		c.Fix = installFix
	case battery.SourceObserved:
		c.Status = Warn
		c.Summary = fmt.Sprintf("No configured charge limit found, but the battery is holding at %d%% on AC%s (likely macOS Optimized Battery Charging, which still tops up to 100%%)%s",
			lim.Pct, dailySocNote(b), targetNote)
		c.Fix = installFix
	default:
		c.Status = Fail
		c.Summary = fmt.Sprintf("No charge limit active (battery at %d%%, charging=%v); 24/7 AC keeps the cells near 100%% and risks swelling%s",
			b.Percent, b.IsCharging, targetNote)
		c.Fix = installFix
	}
	return c
}

func dailySocNote(b battery.Info) string {
	if b.DailyMaxSoc == 0 {
		return ""
	}
	return fmt.Sprintf(", daily SoC %d-%d%%", b.DailyMinSoc, b.DailyMaxSoc)
}

// evaluateBatteryHistory warns when the agent is not writing the daily
// battery log, without which battery ageing cannot be tracked.
func evaluateBatteryHistory(t history.Trend) Check {
	c := Check{ID: "battery.history", Category: "Battery"}
	switch {
	case t.Records == 0:
		c.Status = Warn
		c.Summary = "No battery history recorded; the noglass agent is not running here, so battery ageing is not tracked"
		c.Fix = "sudo noglass agent install"
	case t.Stale:
		c.Status = Warn
		c.Summary = fmt.Sprintf("Battery history is stale: newest snapshot is %.1f days old (%s); the noglass agent is not recording", t.AgeDays, t.LastDate)
		c.Fix = "sudo launchctl print system/io.noglass.agent || sudo noglass agent install"
	default:
		c.Status = Pass
		c.Summary = fmt.Sprintf("Battery history current (%d daily records, trend %s)", t.Records, t.Label)
	}
	return c
}
