package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/power"
	"github.com/vaclavik-xyz/noglass/internal/sysinfo"
	"github.com/vaclavik-xyz/noglass/internal/system"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
	"github.com/spf13/cobra"
)

type statusPayload struct {
	Host      sysinfo.Info     `json:"host"`
	Power     power.State      `json:"power"`
	Battery   battery.Info     `json:"battery"`
	Tailscale tailscale.Status `json:"tailscale"`
	System    system.State     `json:"system"`
	// Same key as agent.NodeSnapshot so `fleet` over ssh gets the trend too.
	BatteryTrend *history.Trend `json:"battery_trend,omitempty"`
}

func newStatusCmd() *cobra.Command {
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show hardware, power, battery, Tailscale, and storage snapshot",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			r := execx.NewOSRunner(true)

			pwr, _ := power.Inspect(ctx, r)
			payload := statusPayload{
				Host:      sysinfo.Collect(ctx, r),
				Power:     pwr,
				Battery:   battery.Inspect(ctx, r),
				Tailscale: tailscale.Inspect(ctx, r),
				System:    system.Inspect(ctx, r),
			}
			if payload.Battery.Present {
				if recs, err := history.Load(history.DefaultPath); err == nil {
					tr := history.ComputeTrend(recs, time.Now())
					payload.BatteryTrend = &tr
				}
			}

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(payload)
			}

			printStatusTable(payload)
			return nil
		},
	}

	cmd.Flags().BoolVar(&asJSON, "json", false, "output machine-readable JSON")
	return cmd
}

func printStatusTable(p statusPayload) {
	fmt.Printf("noglass status — %s\n", p.Host.Hostname)
	fmt.Println("────────────────────────────────────────────────────────────")
	if hw := p.Host.HardwareSummary(); hw != "" {
		fmt.Printf("Hardware   : %s\n", hw)
	} else {
		fmt.Printf("Hardware   : %s | %s (%d cores, %.0f GB RAM)\n", p.Host.Model, p.Host.CPU, p.Host.CPUCores, p.Host.MemoryGB)
	}
	if id := p.Host.HardwareIdentity(); id != "" {
		fmt.Printf("Identity   : %s\n", id)
	}
	fmt.Printf("macOS      : %s (%s) [%s]", p.Host.MacOSVersion, p.Host.MacOSBuild, p.Host.Arch)
	if p.Host.TahoePrebootSSH {
		fmt.Print(" • Tahoe pre-boot SSH capable")
	}
	fmt.Println()
	if p.Host.Uptime != "" {
		fmt.Printf("Uptime     : %s (load: %s)\n", p.Host.Uptime, p.Host.LoadAvg)
	}

	// Power
	fmt.Printf("Power (AC) : sleep=%d  autorestart=%d  womp=%d  SleepDisabled=%v  caffeinate=%v\n",
		p.Power.AC["sleep"], p.Power.AC["autorestart"], p.Power.AC["womp"],
		p.Power.SleepDisabled, p.Power.CaffeinateRunning)

	// Battery
	if p.Battery.Present {
		limitStr := p.Battery.EffectiveLimit().String()
		fmt.Printf("Battery    : %d%% (%s) | health %.1f%% (%d cycles) | %.1f°C | %.1fW | limit: %s\n",
			p.Battery.Percent, p.Battery.PowerSource, p.Battery.HealthPercent,
			p.Battery.CycleCount, p.Battery.TempCelsius, p.Battery.PowerWatts, limitStr)
		if p.BatteryTrend != nil {
			fmt.Printf("Battery age: %s (noglass battery history)\n", p.BatteryTrend.Short())
		}
	} else {
		fmt.Println("Battery    : none (desktop Mac / no internal battery)")
	}

	// Tailscale
	tsMode := "not installed"
	if p.Tailscale.SystemDaemon {
		tsMode = fmt.Sprintf("system-daemon (%s, KeepAlive=%v)", p.Tailscale.BackendState, p.Tailscale.DaemonKeepAlive)
	} else if p.Tailscale.GUIAppPresent {
		tsMode = fmt.Sprintf("GUI app only (%s) [!]", p.Tailscale.BackendState)
	} else if p.Tailscale.Installed {
		tsMode = fmt.Sprintf("CLI installed, no daemon (%s)", p.Tailscale.BackendState)
	}
	fmt.Printf("Tailscale  : %s", tsMode)
	if p.Tailscale.DNSName != "" {
		fmt.Printf(" • %s", p.Tailscale.DNSName)
	}
	fmt.Println()

	// Security & Storage
	fvStr := "unknown"
	if p.Host.FileVaultEnabled != nil {
		if *p.Host.FileVaultEnabled {
			fvStr = "On"
		} else {
			fvStr = "Off"
		}
	}
	fmt.Printf("Security   : FileVault=%s | RemoteLogin=%v | SSHDropIn=%v | XcodeCLT=%v\n",
		fvStr, p.System.RemoteLoginEnabled, p.System.SSHDropInPresent, p.System.XcodeCLTPresent)

	wear := ""
	if p.Host.Disk.PercentageUsed != nil {
		wear = fmt.Sprintf(" | NVMe wear %d%%", *p.Host.Disk.PercentageUsed)
	}
	fmt.Printf("Storage    : disk0 SMART=%s | root free %s%s\n",
		nonEmpty(p.Host.Disk.SMARTStatus, "unknown"),
		nonEmpty(p.Host.Disk.RootFreeGB, "?"),
		wear)
}

func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
