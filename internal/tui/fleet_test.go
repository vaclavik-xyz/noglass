package tui

import (
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
)

func node(b battery.Info, tr *history.Trend) fleet.NodeState {
	return fleet.NodeState{Name: "neptun", Headless: true, Via: "ssh",
		Peer:     tailscale.Peer{Online: true},
		Snapshot: &agent.NodeSnapshot{Battery: b, BatteryTrend: tr}}
}

func TestPowerCellUsesEffectiveLimit(t *testing.T) {
	ac := battery.Info{Present: true, PowerSource: "AC Power", ExternalConnected: true, Percent: 80}
	macos := ac
	macos.OSChargeLimitPct, macos.OSChargeLimitReason = 80, battery.ReasonManualChargeLimit
	batt := ac
	batt.ChargeLimitPct, batt.LimiterBackend = 70, "batt"
	full := ac
	full.Percent = 100

	for _, c := range []struct {
		b    battery.Info
		want string
	}{
		{macos, "AC 80% cap 80% macOS"},
		{batt, "AC 80% cap 70%"},
		{ac, "AC 80% held 80%"},
		{full, "AC 100% no cap"},
	} {
		row := formatNodeRow(node(c.b, nil))
		if !strings.Contains(row, c.want) {
			t.Errorf("row %q missing %q", row, c.want)
		}
	}
}

func TestBattAgeShowsStale(t *testing.T) {
	tr := history.Trend{Records: 40, Stale: true, AgeDays: 5.2}
	tr.Label = tr.Short()
	b := battery.Info{Present: true, PowerSource: "AC Power", Percent: 80}
	if row := formatNodeRow(node(b, &tr)); !strings.Contains(row, "stale 5d") {
		t.Fatalf("row %q must show stale 5d", row)
	}
}

func TestDeviceColumn(t *testing.T) {
	n := node(battery.Info{}, nil)
	n.HardwareLabel = `MBP 14" M4 16/512`
	if row := formatNodeRow(n); !strings.Contains(row, `MBP 14" M4 16/512`) {
		t.Fatalf("row %q missing device label", row)
	}
}
