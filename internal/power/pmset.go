package power

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

const (
	CaffeinateLabel     = "io.noglass.caffeinate"
	CaffeinatePlistPath = "/Library/LaunchDaemons/io.noglass.caffeinate.plist"
)

// State represents parsed macOS power management settings.
type State struct {
	AC                map[string]int `json:"ac"`
	Battery           map[string]int `json:"battery,omitempty"`
	SleepDisabled     bool           `json:"sleep_disabled"`
	CaffeinateManaged bool           `json:"caffeinate_daemon_installed"`
	CaffeinateRunning bool           `json:"caffeinate_daemon_running"`
}

// Inspect reads `pmset -g custom`, `pmset -g`, and checks the caffeinate LaunchDaemon.
func Inspect(ctx context.Context, r execx.Runner) (State, error) {
	st := State{
		AC:      map[string]int{},
		Battery: map[string]int{},
	}

	if res, err := r.Run(ctx, "pmset", "-g", "custom"); err == nil {
		ac, batt := ParseCustom(res.Stdout)
		st.AC = ac
		st.Battery = batt
	} else {
		return st, fmt.Errorf("pmset -g custom: %w", err)
	}

	if res, err := r.Run(ctx, "pmset", "-g"); err == nil {
		live := ParseKeyValues(res.Stdout)
		if v, ok := live["SleepDisabled"]; ok && v == 1 {
			st.SleepDisabled = true
		}
	}

	if _, err := r.Stat(CaffeinatePlistPath); err == nil {
		st.CaffeinateManaged = true
	}
	if res, err := r.Run(ctx, "launchctl", "print", "system/"+CaffeinateLabel); err == nil && strings.Contains(res.Stdout, "state = running") {
		st.CaffeinateRunning = true
	}

	return st, nil
}

// ParseCustom parses the sectioned output of `pmset -g custom`.
func ParseCustom(out string) (ac map[string]int, battery map[string]int) {
	ac = map[string]int{}
	battery = map[string]int{}

	var current map[string]int
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "AC Power"):
			current = ac
			continue
		case strings.HasPrefix(line, "Battery Power"):
			current = battery
			continue
		}
		if current == nil {
			continue
		}
		if k, v, ok := parsePMSetLine(line); ok {
			current[k] = v
		}
	}
	return ac, battery
}

// ParseKeyValues parses flat `pmset -g` output.
func ParseKeyValues(out string) map[string]int {
	res := map[string]int{}
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasSuffix(line, ":") {
			continue
		}
		// Strip trailing parenthetical notes like "(sleep prevented by ...)"
		if idx := strings.Index(line, "("); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if k, v, ok := parsePMSetLine(line); ok {
			res[k] = v
		}
	}
	return res
}

func parsePMSetLine(line string) (string, int, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return "", 0, false
	}
	val, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		return "", 0, false
	}
	key := strings.Join(fields[:len(fields)-1], " ")
	return key, val, true
}

// Apply converges macOS pmset values and the caffeinate LaunchDaemon to match cfg.
func Apply(ctx context.Context, r execx.Runner, cfg config.PowerConfig) ([]string, error) {
	var changes []string
	var pmsetArgs []string

	if cfg.Sleep != nil {
		if !*cfg.Sleep {
			pmsetArgs = append(pmsetArgs, "sleep", "0", "standby", "0", "autopoweroff", "0")
		} else {
			pmsetArgs = append(pmsetArgs, "sleep", "10")
		}
	}
	if cfg.DiskSleep != nil && !*cfg.DiskSleep {
		pmsetArgs = append(pmsetArgs, "disksleep", "0")
	}
	if cfg.DisplaySleep != nil && !*cfg.DisplaySleep {
		pmsetArgs = append(pmsetArgs, "displaysleep", "0")
	}
	if cfg.DisableLidSleep != nil {
		if *cfg.DisableLidSleep {
			pmsetArgs = append(pmsetArgs, "disablesleep", "1")
		} else {
			pmsetArgs = append(pmsetArgs, "disablesleep", "0")
		}
	}
	if cfg.AutoRestartOnPowerLoss != nil {
		if *cfg.AutoRestartOnPowerLoss {
			pmsetArgs = append(pmsetArgs, "autorestart", "1")
		} else {
			pmsetArgs = append(pmsetArgs, "autorestart", "0")
		}
	}
	if cfg.WakeOnLAN != nil {
		if *cfg.WakeOnLAN {
			pmsetArgs = append(pmsetArgs, "womp", "1")
		} else {
			pmsetArgs = append(pmsetArgs, "womp", "0")
		}
	}
	if cfg.TCPKeepAlive != nil {
		if *cfg.TCPKeepAlive {
			pmsetArgs = append(pmsetArgs, "tcpkeepalive", "1")
		} else {
			pmsetArgs = append(pmsetArgs, "tcpkeepalive", "0")
		}
	}

	if len(pmsetArgs) > 0 {
		args := append([]string{"-a"}, pmsetArgs...)
		if _, err := r.Mutate(ctx, "configure pmset", "pmset", args...); err != nil {
			return changes, fmt.Errorf("apply pmset: %w", err)
		}
		changes = append(changes, "pmset -a "+strings.Join(pmsetArgs, " "))
	}

	if cfg.CaffeinateDaemon != nil {
		if *cfg.CaffeinateDaemon {
			if err := installCaffeinateDaemon(ctx, r); err != nil {
				return changes, err
			}
			changes = append(changes, "installed "+CaffeinatePlistPath)
		} else {
			_, _ = r.Mutate(ctx, "bootout caffeinate daemon", "launchctl", "bootout", "system", CaffeinatePlistPath)
			changes = append(changes, "disabled "+CaffeinateLabel)
		}
	}

	return changes, nil
}

// CaffeinatePlist returns the XML LaunchDaemon definition for caffeinate.
func CaffeinatePlist() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>` + CaffeinateLabel + `</string>
    <key>ProgramArguments</key>
    <array>
        <string>/usr/bin/caffeinate</string>
        <string>-dimsu</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
</dict>
</plist>
`
}

func installCaffeinateDaemon(ctx context.Context, r execx.Runner) error {
	if err := r.WriteFile(CaffeinatePlistPath, []byte(CaffeinatePlist()), 0o644); err != nil {
		return fmt.Errorf("write caffeinate plist: %w", err)
	}
	_, _ = r.Mutate(ctx, "reload caffeinate (bootout)", "launchctl", "bootout", "system", CaffeinatePlistPath)
	if !r.DryRun() {
		waitLaunchdUnloaded(ctx, r, "system/"+CaffeinateLabel)
	}
	if _, err := r.Mutate(ctx, "load caffeinate LaunchDaemon", "launchctl", "bootstrap", "system", CaffeinatePlistPath); err != nil {
		return fmt.Errorf("bootstrap caffeinate LaunchDaemon: %w", err)
	}
	return nil
}

func waitLaunchdUnloaded(ctx context.Context, r execx.Runner, serviceTarget string) {
	for i := 0; i < 10; i++ {
		if _, err := r.Run(ctx, "launchctl", "print", serviceTarget); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}
