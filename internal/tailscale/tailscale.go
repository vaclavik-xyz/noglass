package tailscale

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

const (
	SystemDaemonPlist   = "/Library/LaunchDaemons/com.tailscale.tailscaled.plist"
	HomebrewDaemonPlist = "/Library/LaunchDaemons/homebrew.mxcl.tailscale.plist"
	// BrewServiceDaemonPlist is what `sudo brew services start tailscale`
	// writes on current Homebrew (the label moved from homebrew.mxcl.* to
	// sh.brew.*). Missing it made doctor warn and apply install a second,
	// conflicting tailscaled via install-system-daemon.
	BrewServiceDaemonPlist = "/Library/LaunchDaemons/sh.brew.tailscale.plist"
	GUIAppPath             = "/Applications/Tailscale.app"
)

// Status summarizes the local Tailscale installation and daemon readiness.
type Status struct {
	Installed       bool   `json:"installed"`
	BinaryPath      string `json:"binary_path,omitempty"`
	GUIAppPresent   bool   `json:"gui_app_present"`
	SystemDaemon    bool   `json:"system_daemon"`
	DaemonPlistPath string `json:"daemon_plist_path,omitempty"`
	DaemonKeepAlive bool   `json:"daemon_keep_alive"`
	// DaemonPlistUnreadable is set when the plist exists but this process
	// cannot read it: `tailscaled install-system-daemon` writes it with mode
	// 0700, so a non-root doctor cannot see KeepAlive. apply fixes the mode.
	DaemonPlistUnreadable bool     `json:"daemon_plist_unreadable,omitempty"`
	BackendState          string   `json:"backend_state,omitempty"`
	DNSName               string   `json:"dns_name,omitempty"`
	TailscaleIPs          []string `json:"tailscale_ips,omitempty"`
	Online                bool     `json:"online"`
	TailscaleSSHEnab      bool     `json:"tailscale_ssh_enabled"`
}

type tsStatusJSON struct {
	BackendState string `json:"BackendState"`
	Self         struct {
		DNSName      string   `json:"DNSName"`
		TailscaleIPs []string `json:"TailscaleIPs"`
		Online       bool     `json:"Online"`
		HostName     string   `json:"HostName"`
	} `json:"Self"`
}

// Inspect checks how Tailscale is installed (GUI vs system LaunchDaemon) and queries its state.
func Inspect(ctx context.Context, r execx.Runner) Status {
	st := Status{}

	if p, err := findTailscaleBin(r); err == nil {
		st.Installed = true
		st.BinaryPath = p
	}
	if _, err := r.Stat(GUIAppPath); err == nil {
		st.GUIAppPresent = true
	}

	for _, plist := range []string{SystemDaemonPlist, BrewServiceDaemonPlist, HomebrewDaemonPlist} {
		if raw, err := r.ReadFile(plist); err == nil {
			st.SystemDaemon = true
			st.DaemonPlistPath = plist
			st.DaemonKeepAlive = HasKeepAlive(string(raw))
			break
		}
		if _, err := r.Stat(plist); err == nil {
			st.SystemDaemon = true
			st.DaemonPlistPath = plist
			st.DaemonPlistUnreadable = true
			break
		}
	}

	if st.Installed {
		if res, err := r.Run(ctx, st.BinaryPath, "status", "--json"); err == nil && strings.TrimSpace(res.Stdout) != "" {
			parseStatusJSON(res.Stdout, &st)
		}
		if res, err := r.Run(ctx, st.BinaryPath, "debug", "prefs"); err == nil {
			if strings.Contains(res.Stdout, `"RunSSH": true`) {
				st.TailscaleSSHEnab = true
			}
		}
	}

	return st
}

// HasKeepAlive checks whether a LaunchDaemon plist enables KeepAlive.
func HasKeepAlive(plistXML string) bool {
	compact := strings.Join(strings.Fields(plistXML), "")
	return strings.Contains(compact, "<key>KeepAlive</key><true/>") ||
		strings.Contains(compact, "<key>KeepAlive</key><dict>")
}

func parseStatusJSON(raw string, st *Status) {
	var parsed tsStatusJSON
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return
	}
	st.BackendState = parsed.BackendState
	st.DNSName = strings.TrimSuffix(parsed.Self.DNSName, ".")
	st.TailscaleIPs = parsed.Self.TailscaleIPs
	st.Online = parsed.Self.Online || parsed.BackendState == "Running"
}

func findTailscaleBin(r execx.Runner) (string, error) {
	if p, err := r.LookPath("tailscale"); err == nil {
		return p, nil
	}
	for _, c := range []string{
		"/opt/homebrew/bin/tailscale",
		"/usr/local/bin/tailscale",
		"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
	} {
		if _, err := r.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("tailscale binary not found")
}

func findTailscaledBin(r execx.Runner) (string, error) {
	if p, err := r.LookPath("tailscaled"); err == nil {
		return p, nil
	}
	for _, c := range []string{
		"/opt/homebrew/bin/tailscaled",
		"/usr/local/bin/tailscaled",
	} {
		if _, err := r.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("tailscaled binary not found")
}

// Apply ensures open-source `tailscaled` runs as a pre-login LaunchDaemon and joins the tailnet.
func Apply(ctx context.Context, r execx.Runner, cfg config.TailscaleConfig) ([]string, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	var changes []string

	tailscaledBin, err := findTailscaledBin(r)
	installedBrewFormula := false
	if err != nil {
		if brew, berr := r.LookPath("brew"); berr == nil {
			if err := brewInstall(ctx, r, brew, "tailscale"); err != nil {
				return changes, fmt.Errorf("brew install tailscale: %w", err)
			}
			changes = append(changes, "installed tailscale formula via Homebrew")
			tailscaledBin = "/opt/homebrew/bin/tailscaled"
			installedBrewFormula = true
		} else if r.DryRun() {
			tailscaledBin = "tailscaled"
		} else {
			return changes, fmt.Errorf("tailscaled not found (install Homebrew formula `brew install tailscale` or standalone tailscaled)")
		}
	}

	st := Inspect(ctx, r)
	if !st.SystemDaemon {
		if _, err := r.Mutate(ctx, "install tailscaled system LaunchDaemon", tailscaledBin, "install-system-daemon"); err != nil {
			return changes, fmt.Errorf("tailscaled install-system-daemon: %w", err)
		}
		changes = append(changes, "installed tailscaled system LaunchDaemon")
		st.DaemonPlistPath = SystemDaemonPlist
	}

	// install-system-daemon writes its plist with mode 0700, which hides it
	// from a non-root doctor. LaunchDaemon plists are normally 0644.
	if plistPath := st.DaemonPlistPath; plistPath != "" {
		if fi, err := r.Stat(plistPath); (err == nil && fi.Mode().Perm() != 0o644) || (err != nil && r.DryRun()) {
			if _, err := r.Mutate(ctx, "make tailscaled plist world-readable", "chmod", "644", plistPath); err != nil {
				return changes, fmt.Errorf("chmod %s: %w", plistPath, err)
			}
			changes = append(changes, "set "+plistPath+" to mode 0644")
		}
	}

	// Ensure KeepAlive is present on the LaunchDaemon plist (requires bootout+bootstrap to reload plist)
	if plistPath := st.DaemonPlistPath; plistPath != "" && !st.DaemonKeepAlive {
		if raw, err := r.ReadFile(plistPath); err == nil {
			patched := EnsureKeepAlivePlist(string(raw))
			if patched != string(raw) {
				if err := r.WriteFile(plistPath, []byte(patched), 0o644); err != nil {
					return changes, fmt.Errorf("patch KeepAlive in %s: %w", plistPath, err)
				}
				_, _ = r.Mutate(ctx, "bootout tailscaled to reload plist", "launchctl", "bootout", "system", plistPath)
				if !r.DryRun() {
					time.Sleep(400 * time.Millisecond)
				}
				if _, err := r.Mutate(ctx, "bootstrap patched tailscaled plist", "launchctl", "bootstrap", "system", plistPath); err != nil {
					return changes, fmt.Errorf("reload tailscaled plist: %w", err)
				}
				changes = append(changes, "enabled KeepAlive in "+plistPath)
			}
		}
	}

	// Keep the daemon copy in step with `brew upgrade` (see DaemonTailscaled).
	if _, err := r.Stat(BrewTailscaled); err == nil || installedBrewFormula || r.DryRun() {
		installed, err := ensureRefreshDaemon(ctx, r)
		if err != nil {
			return changes, err
		}
		if installed {
			changes = append(changes, "installed nightly tailscaled refresh ("+RefreshPlistPath+")")
		}
	}

	// Always talk to the CLI binary paired with tailscaled, never the GUI app bundle.
	tsBin := "/opt/homebrew/bin/tailscale"
	if !installedBrewFormula {
		if p, err := findTailscaleCLIBin(r); err == nil {
			tsBin = p
		}
	}

	// Use `tailscale up --reset` with authkey for initial join, or `tailscale set` when already online
	// so repeated applies never fail with "requires mentioning all non-default flags".
	if cfg.AuthKey != "" {
		upArgs := []string{"up", "--reset", "--authkey=" + cfg.AuthKey}
		if cfg.SSH {
			upArgs = append(upArgs, "--ssh")
		}
		if cfg.AcceptDNS {
			upArgs = append(upArgs, "--accept-dns=true")
		}
		if cfg.Hostname != "" {
			upArgs = append(upArgs, "--hostname="+cfg.Hostname)
		}
		if len(cfg.Tags) > 0 {
			upArgs = append(upArgs, "--advertise-tags="+strings.Join(cfg.Tags, ","))
		}
		if _, err := r.Mutate(ctx, "join tailnet via tailscale up", tsBin, upArgs...); err != nil {
			return changes, fmt.Errorf("tailscale up: %w", err)
		}
		changes = append(changes, "joined tailnet via tailscale up")
	} else if st.Online || r.DryRun() {
		setArgs := []string{"set"}
		if cfg.SSH {
			setArgs = append(setArgs, "--ssh")
		}
		if cfg.AcceptDNS {
			setArgs = append(setArgs, "--accept-dns=true")
		}
		if cfg.Hostname != "" {
			setArgs = append(setArgs, "--hostname="+cfg.Hostname)
		}
		if len(setArgs) > 1 {
			if _, err := r.Mutate(ctx, "update tailscale settings", tsBin, setArgs...); err != nil {
				return changes, fmt.Errorf("tailscale set: %w", err)
			}
			changes = append(changes, "applied tailscale set flags")
		}
	}

	return changes, nil
}

func findTailscaleCLIBin(r execx.Runner) (string, error) {
	if p, err := r.LookPath("tailscale"); err == nil && !strings.Contains(p, "Tailscale.app") {
		return p, nil
	}
	for _, c := range []string{"/opt/homebrew/bin/tailscale", "/usr/local/bin/tailscale"} {
		if _, err := r.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("standalone tailscale CLI not found")
}

func brewInstall(ctx context.Context, r execx.Runner, brewPath, formula string) error {
	if r.IsRoot() {
		if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" && sudoUser != "root" {
			_, err := r.Mutate(ctx, "install "+formula+" via Homebrew as "+sudoUser, "sudo", "-u", sudoUser, brewPath, "install", formula)
			return err
		}
	}
	_, err := r.Mutate(ctx, "install "+formula+" via Homebrew", brewPath, "install", formula)
	return err
}

// EnsureKeepAlivePlist injects <key>KeepAlive</key><true/> before the closing </dict> if missing.
func EnsureKeepAlivePlist(xml string) string {
	if HasKeepAlive(xml) {
		return xml
	}
	idx := strings.LastIndex(xml, "</dict>")
	if idx < 0 {
		return xml
	}
	return xml[:idx] + "    <key>KeepAlive</key>\n    <true/>\n" + xml[idx:]
}
