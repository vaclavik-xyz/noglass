package system

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// 00-noglass.conf sorts before Apple's 100-*.conf so first-match-wins sshd directives apply.
const SSHDropInPath = "/etc/ssh/sshd_config.d/00-noglass.conf"

// State captures SSH, Xcode CLT, and desktop-service status on the host.
type State struct {
	RemoteLoginEnabled bool `json:"remote_login_enabled"`
	SSHDropInPresent   bool `json:"ssh_dropin_present"`
	XcodeCLTPresent    bool `json:"xcode_clt_present"`
	SpotlightDisabled  bool `json:"spotlight_disabled"`

	ScreenSharing ScreenSharingState `json:"screen_sharing"`
}

// Inspect checks SSH, drop-in hardening, Xcode CLT, and Spotlight state.
func Inspect(ctx context.Context, r execx.Runner) State {
	st := State{}

	if res, err := r.Run(ctx, "launchctl", "print-disabled", "system"); err == nil {
		if strings.Contains(res.Stdout, `"com.openssh.sshd" => enabled`) ||
			strings.Contains(res.Stdout, `"com.openssh.sshd" => false`) {
			st.RemoteLoginEnabled = true
		}
		st.ScreenSharing.Enabled = screenSharingEnabled(res.Stdout)
	}
	if st.ScreenSharing.Enabled {
		st.ScreenSharing.Capture, st.ScreenSharing.Control = inspectScreenSharingTCC(ctx, r)
	}
	if !st.RemoteLoginEnabled {
		if res, err := r.Run(ctx, "launchctl", "print", "system/com.openssh.sshd"); err == nil && strings.Contains(res.Stdout, "com.openssh.sshd") {
			st.RemoteLoginEnabled = true
		}
	}

	if _, err := r.Stat(SSHDropInPath); err == nil {
		st.SSHDropInPresent = true
	}

	if res, err := r.Run(ctx, "xcode-select", "-p"); err == nil && strings.TrimSpace(res.Stdout) != "" {
		st.XcodeCLTPresent = true
	}

	if res, err := r.Run(ctx, "mdutil", "-s", "/"); err == nil {
		if strings.Contains(strings.ToLower(res.Stdout), "indexing disabled") {
			st.SpotlightDisabled = true
		}
	}

	return st
}

// ApplyHostname sets ComputerName, HostName, and LocalHostName via scutil.
func ApplyHostname(ctx context.Context, r execx.Runner, hostname string) ([]string, error) {
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		return nil, nil
	}
	var changes []string
	for _, key := range []string{"ComputerName", "HostName", "LocalHostName"} {
		if _, err := r.Mutate(ctx, "set "+key, "scutil", "--set", key, hostname); err != nil {
			return changes, fmt.Errorf("scutil --set %s %s: %w", key, hostname, err)
		}
	}
	changes = append(changes, "set hostname to "+hostname)
	return changes, nil
}

// ApplySSH safely enables Remote Login, installs authorized_keys with correct ownership FIRST,
// verifies at least one valid SSH public key exists before disabling password authentication,
// validates sshd syntax with `sshd -t`, and only then reloads sshd.
func ApplySSH(ctx context.Context, r execx.Runner, cfg config.SSHConfig) ([]string, error) {
	var changes []string

	// 1. Enable Remote Login via launchctl (works without Full Disk Access, unlike systemsetup)
	if config.BoolVal(cfg.EnableRemoteLogin, false) {
		st := Inspect(ctx, r)
		if !st.RemoteLoginEnabled || r.DryRun() {
			_, _ = r.Mutate(ctx, "enable com.openssh.sshd", "launchctl", "enable", "system/com.openssh.sshd")
			if _, err := r.Mutate(ctx, "bootstrap sshd LaunchDaemon", "launchctl", "bootstrap", "system", "/System/Library/LaunchDaemons/ssh.plist"); err != nil {
				// Already bootstrapped is fine; ensure running via kickstart
				_, _ = r.Mutate(ctx, "start sshd", "launchctl", "kickstart", "system/com.openssh.sshd")
			}
			changes = append(changes, "enabled Remote Login (sshd)")
		}
	}

	// 2. Resolve target user & install authorized_keys BEFORE touching PasswordAuthentication
	authPath, uid, gid, err := resolveAuthorizedKeysTarget(cfg.TargetUser)
	if err != nil {
		return changes, err
	}

	keys := append([]string(nil), cfg.AuthorizedKeys...)
	if strings.HasPrefix(cfg.AuthorizedKeysFrom, "github:") {
		ghUser := strings.TrimPrefix(cfg.AuthorizedKeysFrom, "github:")
		if ghUser != "" {
			if r.DryRun() {
				keys = append(keys, fmt.Sprintf("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDryRunPlaceholder github:%s", ghUser))
			} else {
				fetched, err := FetchGitHubKeys(ctx, ghUser)
				if err != nil {
					return changes, err
				}
				keys = append(keys, fetched...)
			}
		}
	}

	existingBytes, _ := r.ReadFile(authPath)
	mergedKeys, added := MergeAuthorizedKeys(string(existingBytes), keys)
	if len(keys) > 0 && (added > 0 || r.DryRun()) {
		if err := r.WriteFileOwned(authPath, []byte(mergedKeys), 0o600, 0o700, uid, gid); err != nil {
			return changes, fmt.Errorf("write %s: %w", authPath, err)
		}
		changes = append(changes, fmt.Sprintf("updated %s (+%d key(s), owner %d:%d)", authPath, added, uid, gid))
	}

	// 3. Guard against SSH lockout: refuse to disable password auth unless authorized_keys has a valid key
	if cfg.PasswordAuth != nil && !*cfg.PasswordAuth {
		effectiveContent := mergedKeys
		if effectiveContent == "" {
			effectiveContent = string(existingBytes)
		}
		if !HasValidSSHPublicKey(effectiveContent) {
			return changes, fmt.Errorf("refusing to disable SSH password authentication: no valid public key found in %s (add authorized_keys or authorized_keys_from first to avoid lockout)", authPath)
		}
	}

	// 4. Write sshd_config drop-in, validate with `sshd -t`, and reload
	if cfg.PasswordAuth != nil || cfg.ClientAliveSeconds > 0 {
		dropIn := RenderSSHDropIn(cfg)
		if err := r.WriteFile(SSHDropInPath, []byte(dropIn), 0o644); err != nil {
			return changes, fmt.Errorf("write %s: %w", SSHDropInPath, err)
		}
		if !r.DryRun() {
			if res, err := r.Run(ctx, "/usr/sbin/sshd", "-t"); err != nil {
				return changes, fmt.Errorf("sshd -t config validation failed (not reloading): %w (%s)", err, strings.TrimSpace(res.Stderr))
			}
		}
		if _, err := r.Mutate(ctx, "reload sshd", "launchctl", "kickstart", "-k", "system/com.openssh.sshd"); err != nil {
			changes = append(changes, "wrote "+SSHDropInPath+" (sshd restart skipped)")
		} else {
			changes = append(changes, "wrote "+SSHDropInPath+" and reloaded sshd")
		}
	}

	return changes, nil
}

// HasValidSSHPublicKey checks whether an authorized_keys payload contains at least one recognized SSH key.
func HasValidSSHPublicKey(content string) bool {
	validPrefixes := []string{
		"ssh-ed25519 ",
		"ssh-rsa ",
		"ecdsa-sha2-",
		"sk-ssh-ed25519@",
		"sk-ecdsa-sha2-",
	}
	for _, line := range strings.Split(content, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		for _, pfx := range validPrefixes {
			if strings.HasPrefix(trim, pfx) {
				return true
			}
		}
	}
	return false
}

// RenderSSHDropIn builds a clean drop-in sshd configuration for headless nodes.
func RenderSSHDropIn(cfg config.SSHConfig) string {
	var b strings.Builder
	b.WriteString("# Managed by noglass — headless SSH hardening\n")
	if cfg.PasswordAuth != nil {
		if *cfg.PasswordAuth {
			b.WriteString("PasswordAuthentication yes\n")
		} else {
			b.WriteString("PasswordAuthentication no\n")
			b.WriteString("KbdInteractiveAuthentication no\n")
		}
	}
	if cfg.ClientAliveSeconds > 0 {
		fmt.Fprintf(&b, "ClientAliveInterval %d\n", cfg.ClientAliveSeconds)
		b.WriteString("ClientAliveCountMax 3\n")
	}
	return b.String()
}

// MergeAuthorizedKeys appends any keys not already present and returns the merged content and count added.
func MergeAuthorizedKeys(existing string, incoming []string) (string, int) {
	seen := map[string]bool{}
	var lines []string
	for _, l := range strings.Split(existing, "\n") {
		trim := strings.TrimSpace(l)
		if trim == "" {
			continue
		}
		seen[trim] = true
		lines = append(lines, trim)
	}
	added := 0
	for _, k := range incoming {
		trim := strings.TrimSpace(k)
		if trim == "" || seen[trim] {
			continue
		}
		seen[trim] = true
		lines = append(lines, trim)
		added++
	}
	if len(lines) == 0 {
		return "", 0
	}
	return strings.Join(lines, "\n") + "\n", added
}

// FetchGitHubKeys downloads public SSH keys for a GitHub user.
func FetchGitHubKeys(ctx context.Context, username string) ([]string, error) {
	url := fmt.Sprintf("https://github.com/%s.keys", username)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: HTTP %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, line := range strings.Split(string(body), "\n") {
		if trim := strings.TrimSpace(line); trim != "" {
			keys = append(keys, trim)
		}
	}
	return keys, nil
}

func resolveAuthorizedKeysTarget(targetUser string) (path string, uid int, gid int, err error) {
	uid, gid = -1, -1
	if targetUser == "" {
		targetUser = os.Getenv("SUDO_USER")
	}
	if targetUser != "" {
		u, err := user.Lookup(targetUser)
		if err != nil {
			return "", -1, -1, fmt.Errorf("lookup user %q: %w", targetUser, err)
		}
		if v, err := strconv.Atoi(u.Uid); err == nil {
			uid = v
		}
		if v, err := strconv.Atoi(u.Gid); err == nil {
			gid = v
		}
		return filepath.Join(u.HomeDir, ".ssh", "authorized_keys"), uid, gid, nil
	}
	u, err := user.Current()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", -1, -1, herr
		}
		return filepath.Join(home, ".ssh", "authorized_keys"), os.Getuid(), os.Getgid(), nil
	}
	if v, err := strconv.Atoi(u.Uid); err == nil {
		uid = v
	}
	if v, err := strconv.Atoi(u.Gid); err == nil {
		gid = v
	}
	return filepath.Join(u.HomeDir, ".ssh", "authorized_keys"), uid, gid, nil
}

// ApplyDebloat disables unnecessary desktop services for headless server uptime.
func ApplyDebloat(ctx context.Context, r execx.Runner, cfg config.DebloatConfig) ([]string, error) {
	var changes []string
	sudoUser := os.Getenv("SUDO_USER")

	runUserDefaults := func(desc string, args ...string) error {
		if r.IsRoot() && sudoUser != "" && sudoUser != "root" {
			full := append([]string{"-u", sudoUser, "defaults"}, args...)
			_, err := r.Mutate(ctx, desc+" (user "+sudoUser+")", "sudo", full...)
			return err
		}
		_, err := r.Mutate(ctx, desc, "defaults", args...)
		return err
	}

	// Every step is independent, so one failing command (mdutil choking on the
	// sealed Data volume, tmutil hanging on a wedged sandboxd) must not skip
	// the rest. Failures are collected and returned together; changes only
	// lists steps that actually succeeded.
	var errs []error
	step := func(name, change string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return
		}
		changes = append(changes, change)
	}

	if cfg.DisableSpotlight {
		_, err := r.Mutate(ctx, "disable Spotlight indexing", "mdutil", "-a", "-i", "off")
		if err != nil && spotlightRootDisabled(ctx, r) {
			// On modern macOS `mdutil -a` exits 1 because /System/Volumes/Data
			// reports "invalid operation", even though indexing on / (which
			// firmlinks the Data volume) was turned off. Trust the real state.
			err = nil
		}
		step("disable spotlight", "disabled Spotlight indexing", err)
	}
	if cfg.DisableTimeMachine {
		_, err := r.Mutate(ctx, "disable Time Machine auto-backups", "tmutil", "disable")
		step("disable time machine", "disabled Time Machine", err)
	}
	if cfg.DisableScreenSaver {
		step("disable screen saver", "disabled screen saver",
			runUserDefaults("disable screen saver idle time", "-currentHost", "write", "com.apple.screensaver", "idleTime", "-int", "0"))
	}
	if cfg.DisableSiri {
		step("disable siri", "disabled Siri",
			runUserDefaults("disable Siri", "write", "com.apple.assistant.support", "Assistant Enabled", "-bool", "false"))
	}
	switch cfg.AutoOSUpdates {
	case "download-only":
		_, err := r.Mutate(ctx, "disable auto-install of macOS updates", "defaults", "write", "/Library/Preferences/com.apple.SoftwareUpdate", "AutomaticallyInstallMacOSUpdates", "-bool", "false")
		step("os updates", "set OS updates to download-only (no surprise reboots)", err)
	case "off":
		_, err := r.Mutate(ctx, "disable softwareupdate schedule", "softwareupdate", "--schedule", "off")
		step("os updates", "disabled automatic softwareupdate schedule", err)
	}
	if cfg.AcceptXcodeCLTLicense {
		_, err := r.Mutate(ctx, "accept Xcode CLT license", "xcodebuild", "-license", "accept")
		step("xcode license", "accepted Xcode license", err)
	}

	return changes, errors.Join(errs...)
}

// spotlightRootDisabled reports whether `mdutil -s /` says indexing is off.
func spotlightRootDisabled(ctx context.Context, r execx.Runner) bool {
	res, err := r.Run(ctx, "mdutil", "-s", "/")
	if err != nil {
		return false
	}
	return strings.Contains(res.Stdout+res.Stderr, "Indexing disabled")
}
