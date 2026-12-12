package battery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// ChargeController abstracts SMC battery charge-limit management.
// v0.1 drives `charlie0129/batt` (battle-tested across M1-M5 and macOS 26 Tahoe);
// v0.2 adds a native Go/cgo AppleSMC controller implementing the same interface.
type ChargeController interface {
	Name() string
	GetLimit(ctx context.Context) (int, error)
	SetLimit(ctx context.Context, pct int) error
}

// ErrNoController means no charge-limit backend (batt) is installed and none
// could be installed, so a requested charge limit cannot be enforced.
var ErrNoController = errors.New("no SMC charge controller (batt) found")

// BattController wraps the open-source `batt` CLI/daemon.
type BattController struct {
	runner execx.Runner
	bin    string
}

// DetectController returns an available ChargeController or nil if none is installed.
func DetectController(r execx.Runner) ChargeController {
	if p, err := r.LookPath("batt"); err == nil {
		return &BattController{runner: r, bin: p}
	}
	for _, candidate := range []string{"/opt/homebrew/bin/batt", "/usr/local/bin/batt"} {
		if _, err := r.Stat(candidate); err == nil {
			return &BattController{runner: r, bin: candidate}
		}
	}
	return nil
}

func (b *BattController) Name() string { return "batt" }

var reBattLimit = regexp.MustCompile(`(?i)upper\s+limit:\s*(\d+)%`)

func (b *BattController) GetLimit(ctx context.Context) (int, error) {
	res, err := b.runner.Run(ctx, b.bin, "status")
	if err != nil {
		return 0, err
	}
	return ParseBattLimit(res.Stdout), nil
}

// ParseBattLimit extracts the configured upper charge limit percentage from `batt status`.
func ParseBattLimit(out string) int {
	if m := reBattLimit.FindStringSubmatch(out); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	// Fallback: look for "Limit: 70%"
	for _, line := range strings.Split(out, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "limit") && strings.Contains(lower, "%") {
			if m := reBattPct.FindStringSubmatch(line); len(m) == 2 {
				if v, err := strconv.Atoi(m[1]); err == nil {
					return v
				}
			}
		}
	}
	return 0
}

func (b *BattController) SetLimit(ctx context.Context, pct int) error {
	if pct < 20 || pct > 100 {
		return fmt.Errorf("charge limit %d out of safe range (20..100)", pct)
	}
	if _, err := b.runner.Mutate(ctx, "set SMC battery charge limit", b.bin, "limit", strconv.Itoa(pct)); err != nil {
		return fmt.Errorf("batt limit %d: %w", pct, err)
	}
	return nil
}

// ApplyLimit applies the desired charge limit if the host has a battery.
// If `batt` is missing and Homebrew is available, it can install `batt` and start its daemon.
func ApplyLimit(ctx context.Context, r execx.Runner, pct int) (string, error) {
	if pct == 0 {
		return "", nil
	}
	info := Inspect(ctx, r)
	if !info.Present && !r.DryRun() {
		return "skipped battery charge limit (no internal battery detected)", nil
	}

	ctrl := DetectController(r)
	if ctrl == nil {
		if brew, err := r.LookPath("brew"); err == nil {
			if r.IsRoot() && os.Getenv("SUDO_USER") != "" && os.Getenv("SUDO_USER") != "root" {
				if _, err := r.Mutate(ctx, "install batt SMC battery controller", "sudo", "-u", os.Getenv("SUDO_USER"), brew, "install", "batt"); err != nil {
					return "", fmt.Errorf("install batt via brew: %w", err)
				}
			} else if _, err := r.Mutate(ctx, "install batt SMC battery controller", brew, "install", "batt"); err != nil {
				return "", fmt.Errorf("install batt via brew: %w", err)
			}
			if _, err := r.Mutate(ctx, "start batt LaunchDaemon", brew, "services", "start", "batt"); err != nil {
				return "", fmt.Errorf("start batt daemon: %w", err)
			}
			ctrl = &BattController{runner: r, bin: "/opt/homebrew/bin/batt"}
		} else {
			// Never report success without a backend: a profile that asks for
			// a cap must not look converged while the battery sits at 100%.
			return "", fmt.Errorf("%w; charge limit %d%% NOT applied (brew install batt && sudo brew services start batt)", ErrNoController, pct)
		}
	}

	if err := ctrl.SetLimit(ctx, pct); err != nil {
		return "", err
	}
	if r.DryRun() {
		return fmt.Sprintf("would set battery charge limit to %d%% via %s", pct, ctrl.Name()), nil
	}
	// Read the cap back: `batt limit` can exit 0 while its daemon is not
	// running, which would leave the SMC uncapped.
	got, err := ctrl.GetLimit(ctx)
	if err != nil {
		return "", fmt.Errorf("verify charge limit via %s: %w", ctrl.Name(), err)
	}
	if got != pct {
		return "", fmt.Errorf("%s accepted limit %d%% but reports %d%%; is its daemon running? (sudo brew services start batt)", ctrl.Name(), pct, got)
	}
	return fmt.Sprintf("set battery charge limit to %d%% via %s (verified)", pct, ctrl.Name()), nil
}
