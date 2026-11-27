package tart

import "testing"

func TestParseListJSON(t *testing.T) {
	sample := `[
		{"Source":"local","Name":"ci-macos-1","OS":"darwin","Disk":50,"Size":24,"State":"running","Running":true},
		{"Source":"local","Name":"ci-macos-2","OS":"darwin","Disk":50,"Size":22,"State":"stopped","Running":false},
		{"Source":"local","Name":"ubuntu-arm","OS":"linux","Disk":30,"Size":6,"State":"running","Running":true}
	]`
	vms, err := ParseListJSON(sample)
	if err != nil {
		t.Fatalf("ParseListJSON failed: %v", err)
	}
	if len(vms) != 3 {
		t.Fatalf("expected 3 VMs, got %d", len(vms))
	}
	if !vms[0].Running || vms[1].Running || !vms[2].Running {
		t.Fatalf("unexpected running flags: %+v", vms)
	}
}

func TestSanitizeFilePart(t *testing.T) {
	if got := sanitizeFilePart("ci/runner:01"); got != "ci_runner_01" {
		t.Fatalf("unexpected sanitized name: %q", got)
	}
}
