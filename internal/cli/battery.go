package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/spf13/cobra"
)

func newBatteryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "battery",
		Short: "Inspect MacBook battery health/power and manage SMC charge limits",
	}

	var asJSON bool
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show detailed AppleSmartBattery telemetry and active charge limit",
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(true)
			info := battery.Inspect(cmd.Context(), r)
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}
			if !info.Present {
				fmt.Println("No internal battery detected (desktop Mac).")
				return nil
			}
			fmt.Printf("Power Source : %s (AC connected=%v, charging=%v)\n", info.PowerSource, info.ExternalConnected, info.IsCharging)
			fmt.Printf("Charge       : %d%%\n", info.Percent)
			fmt.Printf("Health       : %.1f%% (%d / %d mAh, %d cycles)\n", info.HealthPercent, info.MaxCapacityMah, info.DesignCapacityMah, info.CycleCount)
			fmt.Printf("Electrical   : %.2fV | %.2fA | %.1fW | %.1f°C\n", info.VoltageV, info.AmperageA, info.PowerWatts, info.TempCelsius)
			if info.AdapterWatts > 0 {
				fmt.Printf("AC Adapter   : %dW\n", info.AdapterWatts)
			}
			if lim := info.EffectiveLimit(); lim.Source == battery.SourceNoglass {
				fmt.Printf("Charge Limit : %s\n", lim)
			} else {
				fmt.Printf("Charge Limit : %s (recommended: 60-70%% via noglass for 24/7 plugged-in MacBooks)\n", lim)
			}
			return nil
		},
	}
	statusCmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")

	var dryRun bool
	limitCmd := &cobra.Command{
		Use:   "limit <percent>",
		Short: "Set SMC battery charge limit (20-100%, recommended 60-70% for 24/7 nodes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pct, err := strconv.Atoi(args[0])
			if err != nil || pct < 20 || pct > 100 {
				return fmt.Errorf("percent must be an integer between 20 and 100")
			}
			r := execx.NewOSRunner(dryRun)
			if !dryRun && !r.IsRoot() {
				return fmt.Errorf("setting SMC battery charge limit requires sudo (or pass --dry-run)")
			}
			msg, err := battery.ApplyLimit(cmd.Context(), r, pct)
			if err != nil {
				return err
			}
			fmt.Println(msg)
			return nil
		},
	}
	limitCmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview planned command without applying")

	cmd.AddCommand(statusCmd, limitCmd, newBatteryHistoryCmd())
	return cmd
}
