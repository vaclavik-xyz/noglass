package doctor

import (
	"context"
	"fmt"

	"github.com/vaclavik-xyz/noglass/internal/battery"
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
}

// Run collects live host telemetry and evaluates headless survivability.
func Run(ctx context.Context, r execx.Runner) Report {
	pwr, _ := power.Inspect(ctx, r)
	snap := Snapshot{
		Host:      sysinfo.Collect(ctx, r),
		Power:     pwr,
		Battery:   battery.Inspect(ctx, r),
		Tailscale: tailscale.Inspect(ctx, r),
		System:    system.Inspect(ctx, r),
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
		switch {
		case s.Battery.ChargeLimitPct >= 20 && s.Battery.ChargeLimitPct <= 85:
			add(Check{
				ID:       "battery.charge_limit",
				Category: "Battery",
				Status:   Pass,
				Summary:  fmt.Sprintf("SMC charge limit active at %d%% via %s (prevents 24/7 swelling)", s.Battery.ChargeLimitPct, s.Battery.LimiterBackend),
			})
		case s.Battery.ChargeLimitPct > 85:
			add(Check{
				ID:       "battery.charge_limit",
				Category: "Battery",
				Status:   Warn,
				Summary:  fmt.Sprintf("Charge limit is high (%d%%); 60-80%% is recommended for 24/7 plugged-in MacBooks", s.Battery.ChargeLimitPct),
				Fix:      "sudo noglass battery limit 70",
			})
		default:
			add(Check{
				ID:       "battery.charge_limit",
				Category: "Battery",
				Status:   Fail,
				Summary:  "No SMC battery charge limit detected; 24/7 charging at 100% risks battery swelling",
				Fix:      "brew install batt && sudo brew services start batt && sudo noglass battery limit 70",
			})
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

	// 8. Disk SMART & free space (crucial for salvaged MacBooks)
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
