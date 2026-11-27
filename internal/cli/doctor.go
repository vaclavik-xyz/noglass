package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/vaclavik-xyz/noglass/internal/doctor"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/spf13/cobra"
)

func newDoctorCmd() *cobra.Command {
	var (
		asJSON bool
		strict bool
	)

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run a headless survivability audit (power, battery, Tailscale, FileVault, SSH, SMART)",
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(true)
			rep := doctor.Run(cmd.Context(), r)

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(rep); err != nil {
					return err
				}
			} else {
				printDoctorReport(rep)
			}

			if rep.Failed > 0 || (strict && rep.Warned > 0) {
				return fmt.Errorf("survivability audit reported %d FAIL, %d WARN", rep.Failed, rep.Warned)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&asJSON, "json", false, "output machine-readable JSON")
	cmd.Flags().BoolVar(&strict, "strict", false, "exit non-zero on WARN as well as FAIL")
	return cmd
}

func printDoctorReport(rep doctor.Report) {
	fmt.Printf("noglass doctor — %s (%s, macOS %s)\n", rep.Hostname, rep.Model, rep.MacOS)
	fmt.Println("────────────────────────────────────────────────────────────────────")
	for _, c := range rep.Checks {
		icon := "[PASS]"
		switch c.Status {
		case doctor.Warn:
			icon = "[WARN]"
		case doctor.Fail:
			icon = "[FAIL]"
		}
		fmt.Printf("%-6s %-8s %s\n", icon, c.Category, c.Summary)
		if c.Fix != "" {
			fmt.Printf("                fix: %s\n", c.Fix)
		}
	}
	fmt.Println("────────────────────────────────────────────────────────────────────")
	fmt.Printf("Summary: %d PASS, %d WARN, %d FAIL\n", rep.Passed, rep.Warned, rep.Failed)
}
