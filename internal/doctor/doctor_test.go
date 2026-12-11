package doctor

import (
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/power"
	"github.com/vaclavik-xyz/noglass/internal/sysinfo"
	"github.com/vaclavik-xyz/noglass/internal/system"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
)

func TestEvaluateHealthySlabtop(t *testing.T) {
	fvOff := false
	wear := 8
	rep := Evaluate(Snapshot{
		Host: sysinfo.Info{
			Hostname:         "a2485-01",
			Model:            "MacBookPro18,2",
			Arch:             "arm64",
			AppleSilicon:     true,
			MacOSVersion:     "26.6.1",
			MacOSMajor:       26,
			TahoePrebootSSH:  true,
			FileVaultEnabled: &fvOff,
			Disk: sysinfo.DiskHealth{
				SMARTStatus:    "Verified",
				PercentageUsed: &wear,
				RootFreeGB:     "320.0 GB",
			},
		},
		Power: power.State{
			AC:                map[string]int{"sleep": 0, "autorestart": 1, "womp": 1},
			SleepDisabled:     true,
			CaffeinateRunning: true,
		},
		Battery: battery.Info{
			Present:        true,
			PowerSource:    "AC Power",
			Percent:        70,
			HealthPercent:  91.2,
			CycleCount:     140,
			ChargeLimitPct: 70,
			LimiterBackend: "batt",
		},
		Tailscale: tailscale.Status{
			Installed:       true,
			SystemDaemon:    true,
			DaemonKeepAlive: true,
			Online:          true,
			DNSName:         "a2485-01.tail123.ts.net",
		},
		System: system.State{
			RemoteLoginEnabled: true,
			SSHDropInPresent:   true,
			XcodeCLTPresent:    true,
		},
	})

	if rep.Failed != 0 || rep.Warned != 0 {
		t.Fatalf("expected 0 FAIL / 0 WARN for healthy slabtop, got %d FAIL / %d WARN: %+v", rep.Failed, rep.Warned, rep.Checks)
	}
}

func TestEvaluateBrokenVanillaMacBook(t *testing.T) {
	fvOn := true
	rep := Evaluate(Snapshot{
		Host: sysinfo.Info{
			Hostname:         "raw-a2485",
			Model:            "MacBookPro18,2",
			Arch:             "arm64",
			AppleSilicon:     true,
			MacOSVersion:     "15.4",
			MacOSMajor:       15,
			TahoePrebootSSH:  false,
			FileVaultEnabled: &fvOn,
			Disk:             sysinfo.DiskHealth{SMARTStatus: "Verified", RootFreeGB: "400.0 GB"},
		},
		Power: power.State{
			AC: map[string]int{"sleep": 1, "autorestart": 0},
		},
		Battery: battery.Info{
			Present:       true,
			Percent:       100,
			HealthPercent: 85,
		},
		Tailscale: tailscale.Status{
			Installed:     true,
			GUIAppPresent: true,
			SystemDaemon:  false,
		},
		System: system.State{
			RemoteLoginEnabled: false,
		},
	})

	// Expect failures for sleep, autorestart, battery charge limit, tailscale GUI-only, pre-Tahoe FileVault, SSH disabled
	if rep.Failed < 6 {
		t.Fatalf("expected at least 6 FAIL checks on vanilla MacBook, got %d: %+v", rep.Failed, rep.Checks)
	}
}

func TestAutorestartUnsupportedOnMacBookPasses(t *testing.T) {
	rep := Evaluate(Snapshot{
		Power:   power.State{AC: map[string]int{"sleep": 0}},
		Battery: battery.Info{Present: true, Percent: 70, HealthPercent: 100},
	})
	for _, c := range rep.Checks {
		if c.ID == "power.autorestart" && c.Status != Pass {
			t.Fatalf("MacBook without autorestart setting should pass, got %+v", c)
		}
	}

	// A desktop Mac that lacks the key is still a failure.
	rep = Evaluate(Snapshot{Power: power.State{AC: map[string]int{"sleep": 0}}})
	for _, c := range rep.Checks {
		if c.ID == "power.autorestart" && c.Status != Fail {
			t.Fatalf("desktop without autorestart should fail, got %+v", c)
		}
	}
}
