package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
)

func newBatteryHistoryCmd() *cobra.Command {
	var (
		asJSON bool
		since  string
		path   string
	)
	cmd := &cobra.Command{
		Use:   "history",
		Short: "Show the daily battery log recorded by the noglass agent and its ageing trend",
		RunE: func(cmd *cobra.Command, args []string) error {
			recs, err := history.Load(path)
			if err != nil {
				return err
			}
			trend := history.ComputeTrend(recs, time.Now())
			if since != "" {
				t, err := history.ParseSince(since, time.Now())
				if err != nil {
					return err
				}
				recs = history.Since(recs, t)
			}
			if asJSON {
				if recs == nil {
					recs = []history.Record{}
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(map[string]any{"records": recs, "trend": trend})
			}
			printBatteryHistory(path, recs, trend)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON (records + trend)")
	cmd.Flags().StringVar(&since, "since", "", "only list records since 90d, 12w, 720h or YYYY-MM-DD (the trend always uses the full log)")
	cmd.Flags().StringVar(&path, "file", history.DefaultPath, "battery history log")
	return cmd
}

func printBatteryHistory(path string, recs []history.Record, t history.Trend) {
	if t.Records == 0 {
		fmt.Printf("No battery history in %s yet.\n", path)
		fmt.Println("The noglass agent (sudo noglass agent install) records one snapshot per day.")
		return
	}
	fmt.Printf("%-10s  %7s  %6s  %6s  %6s  %4s  %6s  %s\n", "DATE", "HEALTH", "MAX", "DESIGN", "CYCLES", "SOC", "TEMP", "AC")
	for _, r := range recs {
		ac := "battery"
		if r.ExternalConnected {
			ac = "AC"
			if r.IsCharging {
				ac = "AC charging"
			}
		}
		fmt.Printf("%-10s  %6.1f%%  %6d  %6d  %6d  %3d%%  %5.1f°  %s\n",
			r.Date, r.HealthPercent, r.MaxCapacityMah, r.DesignCapacityMah, r.CycleCount, r.Percent, r.TempCelsius, ac)
	}

	fmt.Printf("\nTrend (%d records, %s → %s, %.0f days", t.Records, t.FirstDate, t.LastDate, t.SpanDays)
	if t.BatterySwapped {
		fmt.Print(", since the last battery replacement")
	}
	fmt.Println("):")
	if t.Stale {
		fmt.Printf("  STALE   : newest snapshot is %.1f days old (%s); the noglass agent is not recording\n", t.AgeDays, t.LastDate)
		fmt.Printf("            (sudo noglass agent install). Figures below describe %s, not today.\n", t.LastDate)
	}
	for _, w := range t.Windows {
		if w.OK {
			fmt.Printf("  %2d days : health %+.1f pp, capacity %+d mAh (%d records)\n", w.Days, w.HealthDelta, w.CapacityDeltaMah, w.Points)
		} else {
			fmt.Printf("  %2d days : not enough data (%s)\n", w.Days, w.Reason)
		}
	}
	if t.CyclesPerDay != nil {
		fmt.Printf("  cycles  : %.2f/day\n", *t.CyclesPerDay)
	} else {
		fmt.Printf("  cycles  : not enough data (%s)\n", t.CyclesReason)
	}
	if last := recs; len(last) > 0 {
		r := last[len(last)-1]
		if r.LifetimeOperatingTime > 0 {
			fmt.Printf("  lifetime: %d h operating, avg %.1f °C, max %d °C (raw gas-gauge LifetimeData)\n",
				r.LifetimeOperatingTime, float64(r.LifetimeAvgTemperature)/10, r.LifetimeMaxTemperature)
		}
	}
}
