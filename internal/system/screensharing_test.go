package system

import (
	"context"
	"errors"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

func TestParseScreenSharingTCC(t *testing.T) {
	cases := []struct {
		out              string
		capture, control string
	}{
		// Healthy host, as written by the System Settings toggle.
		{"kTCCServiceScreenCapture|2\nkTCCServicePostEvent|2\n", TCCGranted, TCCGranted},
		// Enabled only via launchctl/kickstart: no rows at all.
		{"", TCCMissing, TCCMissing},
		// Denied (auth_value 0) counts as missing.
		{"kTCCServiceScreenCapture|0\nkTCCServicePostEvent|2\n", TCCMissing, TCCGranted},
	}
	for _, tc := range cases {
		capture, control := parseScreenSharingTCC(tc.out)
		if capture != tc.capture || control != tc.control {
			t.Fatalf("parse(%q) = %s/%s, want %s/%s", tc.out, capture, control, tc.capture, tc.control)
		}
	}
}

func TestScreenSharingEnabled(t *testing.T) {
	if !screenSharingEnabled("\t\"com.apple.screensharing\" => enabled\n") {
		t.Fatal("enabled entry not detected")
	}
	if screenSharingEnabled("\t\"com.apple.screensharing\" => disabled\n") {
		t.Fatal("disabled entry reported as enabled")
	}
}

// tccRunner answers sqlite3 with a canned result or error.
type tccRunner struct {
	failRunner
	out string
	err error
}

func (r *tccRunner) Run(_ context.Context, name string, _ ...string) (execx.CmdResult, error) {
	if name == "sqlite3" {
		return execx.CmdResult{Stdout: r.out}, r.err
	}
	return execx.CmdResult{}, nil
}

func TestInspectScreenSharingTCCUnreadable(t *testing.T) {
	capture, control := inspectScreenSharingTCC(context.Background(), &tccRunner{err: errors.New("authorization denied")})
	if capture != TCCUnknown || control != TCCUnknown {
		t.Fatalf("unreadable TCC.db should be unknown, got %s/%s", capture, control)
	}
}
