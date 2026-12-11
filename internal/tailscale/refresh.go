package tailscale

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

const (
	RefreshLabel     = "io.noglass.tailscaled-refresh"
	RefreshPlistPath = "/Library/LaunchDaemons/io.noglass.tailscaled-refresh.plist"
	// BrewTailscaled is what `brew upgrade` updates.
	BrewTailscaled = "/opt/homebrew/bin/tailscaled"
	// DaemonTailscaled is the copy `tailscaled install-system-daemon` makes and
	// the LaunchDaemon runs. Homebrew upgrades never touch it, so without the
	// refresh job a headless node keeps the tailscaled version it was set up
	// with forever (the GUI app's auto-update does not apply either).
	DaemonTailscaled = "/usr/local/bin/tailscaled"
)

// RefreshScript copies a newer Homebrew tailscaled over the daemon copy and
// restarts the daemon. It only acts when the plist really runs the copy and
// the versions differ, so it is a no-op on most nights.
func RefreshScript() string {
	return `new=` + BrewTailscaled + `; cur=` + DaemonTailscaled + `
[ -x "$new" ] && [ -x "$cur" ] || exit 0
grep -q "$cur" ` + SystemDaemonPlist + ` 2>/dev/null || exit 0
nv=$("$new" --version 2>/dev/null | head -1); cv=$("$cur" --version 2>/dev/null | head -1)
[ -n "$nv" ] && [ "$nv" != "$cv" ] || exit 0
install -m 755 "$new" "$cur.new" && mv -f "$cur.new" "$cur" || exit 1
launchctl kickstart -k system/com.tailscale.tailscaled
echo "tailscaled refreshed: $cv -> $nv"`
}

// RefreshPlist runs RefreshScript daily at 05:15, after the nightly
// `fleet upgrade` (04:30) has had time to upgrade the Homebrew formula.
func RefreshPlist() string {
	script := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(RefreshScript())
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>` + RefreshLabel + `</string>
    <key>ProgramArguments</key>
    <array>
        <string>/bin/sh</string>
        <string>-c</string>
        <string>` + script + `</string>
    </array>
    <key>StartCalendarInterval</key>
    <dict>
        <key>Hour</key>
        <integer>5</integer>
        <key>Minute</key>
        <integer>15</integer>
    </dict>
    <key>StandardOutPath</key>
    <string>/var/log/noglass-tailscaled-refresh.log</string>
    <key>StandardErrorPath</key>
    <string>/var/log/noglass-tailscaled-refresh.log</string>
</dict>
</plist>
`
}

// ensureRefreshDaemon installs (or updates) the nightly refresh LaunchDaemon.
// It is skipped when the plist on disk already matches.
func ensureRefreshDaemon(ctx context.Context, r execx.Runner) (bool, error) {
	want := RefreshPlist()
	if cur, err := r.ReadFile(RefreshPlistPath); err == nil && string(cur) == want {
		return false, nil
	}
	if err := r.WriteFile(RefreshPlistPath, []byte(want), 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", RefreshPlistPath, err)
	}
	_, _ = r.Mutate(ctx, "reload tailscaled refresh (bootout)", "launchctl", "bootout", "system", RefreshPlistPath)
	if !r.DryRun() {
		// bootstrap fails with EIO while launchd still holds the old job.
		for i := 0; i < 10; i++ {
			if _, err := r.Run(ctx, "launchctl", "print", "system/"+RefreshLabel); err != nil {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	if _, err := r.Mutate(ctx, "load tailscaled refresh LaunchDaemon", "launchctl", "bootstrap", "system", RefreshPlistPath); err != nil {
		return false, fmt.Errorf("bootstrap %s: %w", RefreshLabel, err)
	}
	return true, nil
}
