package sysinfo

import "testing"

func TestParsers(t *testing.T) {
	if got := ParseMajorVersion("26.6.1"); got != 26 {
		t.Fatalf("expected 26, got %d", got)
	}
	if got := ParseMajorVersion("15.4"); got != 15 {
		t.Fatalf("expected 15, got %d", got)
	}

	if fv := ParseFileVault("FileVault is On."); fv == nil || !*fv {
		t.Fatalf("expected FileVault=true, got %v", fv)
	}
	if fv := ParseFileVault("FileVault is Off."); fv == nil || *fv {
		t.Fatalf("expected FileVault=false, got %v", fv)
	}

	up, load := ParseUptime("13:55  up 63 days,  1:06, 2 users, load averages: 1.79 1.56 1.30")
	if up != "63 days,  1:06" || load != "1.79 1.56 1.30" {
		t.Fatalf("unexpected uptime parse: up=%q load=%q", up, load)
	}

	var dh DiskHealth
	parseSmartctlJSON(`{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"percentage_used":12,"temperature":34,"power_on_hours":4200}}`, &dh)
	if dh.SMARTStatus != "Verified" || dh.PercentageUsed == nil || *dh.PercentageUsed != 12 {
		t.Fatalf("unexpected smartctl parse: %+v", dh)
	}
}
