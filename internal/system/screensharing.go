package system

import (
	"context"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// SystemTCCDB is the system-wide TCC database. Reading it needs Full Disk
// Access for the calling process (sshd-keygen-wrapper usually has it when
// Remote Login was enabled with "Allow full disk access for remote users").
// Writing it is blocked by SIP even for root.
const SystemTCCDB = "/Library/Application Support/com.apple.TCC/TCC.db"

// ScreenSharingAgentClient is the TCC client ID that macOS grants Screen
// Recording and Accessibility (PostEvent) to when Screen Sharing or Remote
// Management is switched on in System Settings.
const ScreenSharingAgentClient = "com.apple.screensharing.agent"

// TCC grant states reported in ScreenSharingState.
const (
	TCCGranted = "granted"
	TCCMissing = "missing"
	TCCUnknown = "unknown"
)

// ScreenSharingState describes whether Screen Sharing can actually show and
// control the screen, not only whether the daemon is enabled.
//
// Enabling the daemon from the command line (launchctl or ARD kickstart) does
// not add the agent's TCC grants on macOS 12.1+. Without them a viewer
// authenticates successfully and is then told Screen Sharing is disabled;
// screensharingd logs "screenCapture flag 0 postEvents flag 0". Only the
// System Settings toggle (or MDM) adds the grants, so on a headless Mac this
// has to be done once at a console.
type ScreenSharingState struct {
	Enabled bool `json:"enabled"`
	// Capture is the kTCCServiceScreenCapture grant for the agent.
	Capture string `json:"capture_tcc,omitempty"`
	// Control is the kTCCServicePostEvent grant for the agent.
	Control string `json:"control_tcc,omitempty"`
}

// screenSharingEnabled reports whether launchctl print-disabled lists the
// Screen Sharing daemon as enabled.
func screenSharingEnabled(printDisabled string) bool {
	return strings.Contains(printDisabled, `"com.apple.screensharing" => enabled`) ||
		strings.Contains(printDisabled, `"com.apple.screensharing" => false`)
}

// tccQueryTimeout bounds the TCC.db read. Without Full Disk Access sqlite3
// does not always fail fast: on some hosts it blocks indefinitely, which would
// otherwise stall doctor (and fleet check) for the full runner timeout.
const tccQueryTimeout = 5 * time.Second

// inspectScreenSharingTCC reads the agent's grants from the system TCC
// database. Both are TCCUnknown when the database cannot be read.
func inspectScreenSharingTCC(ctx context.Context, r execx.Runner) (capture, control string) {
	ctx, cancel := context.WithTimeout(ctx, tccQueryTimeout)
	defer cancel()
	query := "select service, auth_value from access where client='" + ScreenSharingAgentClient +
		"' and service in ('kTCCServiceScreenCapture','kTCCServicePostEvent');"
	res, err := r.Run(ctx, "sqlite3", "-readonly", SystemTCCDB, query)
	if err != nil {
		return TCCUnknown, TCCUnknown
	}
	return parseScreenSharingTCC(res.Stdout)
}

// parseScreenSharingTCC parses "service|auth_value" rows; auth_value 2 means
// allowed.
func parseScreenSharingTCC(out string) (capture, control string) {
	capture, control = TCCMissing, TCCMissing
	for _, line := range strings.Split(out, "\n") {
		service, value, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok || value != "2" {
			continue
		}
		switch service {
		case "kTCCServiceScreenCapture":
			capture = TCCGranted
		case "kTCCServicePostEvent":
			control = TCCGranted
		}
	}
	return capture, control
}
