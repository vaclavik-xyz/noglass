package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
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

func TestChargeLimitCheckStates(t *testing.T) {
	neptun := battery.Info{ // macOS built-in Charge Limit holding at 80%, no batt
		Present: true, ExternalConnected: true, Percent: 80,
		DailyMinSoc: 78, DailyMaxSoc: 78,
		OSChargeLimitPct: 80, OSChargeLimitReason: battery.ReasonManualChargeLimit,
	}
	optimized := neptun
	optimized.OSChargeLimitPct, optimized.OSChargeLimitReason = 0, ""
	optPolicy := neptun
	optPolicy.OSChargeLimitReason = "optimizedBatteryCharging"
	full := battery.Info{Present: true, ExternalConnected: true, Percent: 100, DailyMaxSoc: 99}

	cases := []struct {
		name    string
		b       battery.Info
		target  int
		want    Severity
		summary string // substring the summary must contain
		fix     string // substring the fix must contain ("" = no fix)
	}{
		{"batt at target", battery.Info{Present: true, ChargeLimitPct: 70, LimiterBackend: "batt"}, 70, Pass, "70% via batt (matches profile)", ""},
		{"batt off target", battery.Info{Present: true, ChargeLimitPct: 80, LimiterBackend: "batt"}, 70, Warn, "profile target is 70%", "noglass battery limit 70"},
		{"batt no target", battery.Info{Present: true, ChargeLimitPct: 65, LimiterBackend: "batt"}, 0, Pass, "65% via batt", ""},
		{"batt high no target", battery.Info{Present: true, ChargeLimitPct: 90, LimiterBackend: "batt"}, 0, Warn, "high (90%", "limit 70"},
		{"macOS limit vs profile", neptun, 70, Warn, "80% by the macOS built-in Charge Limit, not noglass; profile target is 70%", "brew install batt"},
		{"macOS limit matches target but noglass does not own it", neptun, 80, Warn, "80% by the macOS built-in Charge Limit, not noglass; profile target is 80%", "limit 80"},
		{"macOS limit no target", neptun, 0, Pass, "macOS built-in Charge Limit", ""},
		{"macOS temporary policy", optPolicy, 70, Warn, "temporary macOS charging policy (optimizedBatteryCharging)", "limit 70"},
		{"observed hold", optimized, 70, Warn, "holding at 80% on AC, daily SoC 78-78%", "limit 70"},
		{"no limit", full, 70, Fail, "No charge limit active (battery at 100%", "limit 70"},
		{"no limit no target", full, 0, Fail, "No charge limit active", "limit 70"},
	}
	for _, c := range cases {
		got := evaluateChargeLimit(c.b, c.target)
		if got.Status != c.want || !strings.Contains(got.Summary, c.summary) {
			t.Errorf("%s: got %s %q, want %s containing %q", c.name, got.Status, got.Summary, c.want, c.summary)
		}
		if (c.fix == "") != (got.Fix == "") || !strings.Contains(got.Fix, c.fix) {
			t.Errorf("%s: fix %q, want containing %q", c.name, got.Fix, c.fix)
		}
	}

	// The target flows through Evaluate.
	rep := Evaluate(Snapshot{Battery: neptun, ChargeLimitTarget: 70})
	for _, ch := range rep.Checks {
		if ch.ID == "battery.charge_limit" && ch.Status != Warn {
			t.Fatalf("expected WARN via Evaluate, got %+v", ch)
		}
	}
}

func TestBatteryHistoryCheck(t *testing.T) {
	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var recs []history.Record
	for i := 0; i < 3; i++ {
		recs = append(recs, history.FromInfo(battery.Info{Present: true, DesignCapacityMah: 6249, MaxCapacityMah: 5560, HealthPercent: 89}, day.AddDate(0, 0, i)))
	}
	last := recs[2].Time
	cases := []struct {
		name string
		tr   history.Trend
		want Severity
		sub  string
	}{
		{"no log", history.ComputeTrend(nil, last), Warn, "No battery history recorded"},
		{"current", history.ComputeTrend(recs, last.Add(20*time.Hour)), Pass, "Battery history current (3 daily records"},
		{"stale", history.ComputeTrend(recs, last.Add(5*24*time.Hour)), Warn, "stale: newest snapshot is 5.0 days old (2026-12-03)"},
	}
	for _, c := range cases {
		tr := c.tr
		rep := Evaluate(Snapshot{Battery: battery.Info{Present: true}, BatteryTrend: &tr})
		var got *Check
		for i := range rep.Checks {
			if rep.Checks[i].ID == "battery.history" {
				got = &rep.Checks[i]
			}
		}
		if got == nil || got.Status != c.want || !strings.Contains(got.Summary, c.sub) {
			t.Errorf("%s: got %+v, want %s containing %q", c.name, got, c.want, c.sub)
		}
	}

	// Desktop Macs and unreadable logs produce no history check.
	rep := Evaluate(Snapshot{Battery: battery.Info{Present: true}})
	for _, ch := range rep.Checks {
		if ch.ID == "battery.history" {
			t.Fatalf("no trend, no check: %+v", ch)
		}
	}
}

func TestScreenSharingTCCCheck(t *testing.T) {
	status := func(ss system.ScreenSharingState) (Severity, bool) {
		rep := Evaluate(Snapshot{System: system.State{ScreenSharing: ss}})
		for _, c := range rep.Checks {
			if c.ID == "remote.screen_sharing" {
				return c.Status, true
			}
		}
		return "", false
	}

	if _, found := status(system.ScreenSharingState{Enabled: false}); found {
		t.Fatal("disabled Screen Sharing should not produce a check")
	}
	cases := []struct {
		capture, control string
		want             Severity
	}{
		{system.TCCGranted, system.TCCGranted, Pass},
		{system.TCCMissing, system.TCCMissing, Fail},
		{system.TCCGranted, system.TCCMissing, Fail},
		{system.TCCUnknown, system.TCCUnknown, Warn},
	}
	for _, tc := range cases {
		got, found := status(system.ScreenSharingState{Enabled: true, Capture: tc.capture, Control: tc.control})
		if !found || got != tc.want {
			t.Fatalf("capture=%s control=%s: want %s, got %q (found=%v)", tc.capture, tc.control, tc.want, got, found)
		}
	}
}

func TestTailscaleUnreadablePlistWarns(t *testing.T) {
	rep := Evaluate(Snapshot{Tailscale: tailscale.Status{SystemDaemon: true, DaemonPlistUnreadable: true, Online: true,
		DaemonPlistPath: tailscale.SystemDaemonPlist}})
	for _, c := range rep.Checks {
		if c.ID == "network.tailscale" {
			if c.Status != Warn || !strings.Contains(c.Summary, "not readable") {
				t.Fatalf("want readable-plist warning, got %+v", c)
			}
			return
		}
	}
	t.Fatal("no network.tailscale check")
}
