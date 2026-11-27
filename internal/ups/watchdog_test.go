package ups

import (
	"context"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

func TestWatchdogTransitionsDischargingAndHook(t *testing.T) {
	r := execx.NewOSRunner(true)
	wd := New(config.UPSConfig{
		Enabled:           true,
		WarnAtPercent:     30,
		ShutdownAtPercent: 15,
	}, "a2485-01", r, nil)

	hookCalls := 0
	wd.SetPreShutdownHook(func(ctx context.Context) {
		hookCalls++
	})

	ctx := context.Background()

	// 1. Desktop Mac without battery -> ModeDesktop
	if ev := wd.Evaluate(ctx, battery.Info{Present: false}); ev != nil {
		t.Fatalf("expected no event on desktop Mac, got %+v", ev)
	}
	if wd.Status().Mode != ModeDesktop {
		t.Fatalf("expected ModeDesktop, got %s", wd.Status().Mode)
	}

	// 2. MacBook on AC (not discharging) -> ModeOnAC
	if ev := wd.Evaluate(ctx, battery.Info{Present: true, ExternalConnected: true, PowerSource: "AC Power", Percent: 70, AmperageA: 0}); ev != nil {
		t.Fatalf("expected no event on AC, got %+v", ev)
	}
	if wd.Status().Mode != ModeOnAC {
		t.Fatalf("expected ModeOnAC, got %s", wd.Status().Mode)
	}

	// 3. Even with ExternalConnected=Yes, active discharge (e.g. weak charger / batt adapter off) counts as battery!
	ev := wd.Evaluate(ctx, battery.Info{Present: true, ExternalConnected: true, PowerSource: "AC Power", Percent: 68, AmperageA: -1.5})
	if ev == nil || ev.Type != "power_lost" {
		t.Fatalf("expected power_lost when actively discharging, got %+v", ev)
	}

	// 4. Drops to 28% -> low_battery
	ev = wd.Evaluate(ctx, battery.Info{Present: true, ExternalConnected: false, PowerSource: "Battery Power", Percent: 28, AmperageA: -1.2})
	if ev == nil || ev.Type != "low_battery" {
		t.Fatalf("expected low_battery event, got %+v", ev)
	}

	// 5. Drops to 14% -> shutdown_triggered + preShutdown hook + `shutdown -h now`
	ev = wd.Evaluate(ctx, battery.Info{Present: true, ExternalConnected: false, PowerSource: "Battery Power", Percent: 14, AmperageA: -1.2})
	if ev == nil || ev.Type != "shutdown_triggered" {
		t.Fatalf("expected shutdown_triggered event, got %+v", ev)
	}
	if hookCalls != 1 || len(r.Actions()) != 1 {
		t.Fatalf("expected hookCalls=1 and 1 shutdown action, got hookCalls=%d actions=%v", hookCalls, r.Actions())
	}

	// 6. Still at 13% on next poll -> retries shutdown (without re-running hook)
	_ = wd.Evaluate(ctx, battery.Info{Present: true, ExternalConnected: false, PowerSource: "Battery Power", Percent: 13, AmperageA: -1.2})
	if hookCalls != 1 || len(r.Actions()) != 2 {
		t.Fatalf("expected retry shutdown (2 actions) with hookCalls=1, got hookCalls=%d actions=%v", hookCalls, r.Actions())
	}

	// 7. Power returns -> power_restored
	ev = wd.Evaluate(ctx, battery.Info{Present: true, ExternalConnected: true, PowerSource: "AC Power", Percent: 16, AmperageA: 2.0})
	if ev == nil || ev.Type != "power_restored" {
		t.Fatalf("expected power_restored event, got %+v", ev)
	}
}
