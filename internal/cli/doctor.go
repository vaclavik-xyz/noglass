package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/doctor"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/spf13/cobra"
)

func newDoctorCmd() *cobra.Command {
	var (
		asJSON      bool
		strict      bool
		profilePath string
	)

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run a headless survivability audit (power, battery, Tailscale, FileVault, SSH, SMART)",
		RunE: func(cmd *cobra.Command, args []string) error {
			opts, err := doctorOptions(profilePath)
			if err != nil {
				return err
			}
			r := execx.NewOSRunner(true)
			rep := doctor.Run(cmd.Context(), r, opts)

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
	cmd.Flags().StringVarP(&profilePath, "file", "f", "", "profile whose battery.charge_limit the live cap must match (default: "+defaultProfileRel+" if present)")
	return cmd
}

// defaultProfileRel is where dotfiles render the machine's noglass profile.
const defaultProfileRel = "~/.config/noglass/profile.yaml"

// doctorOptions loads profile expectations. An explicit --file must load; the
// default per-user profile is optional, and a broken one only costs the
// target comparison (reported on stderr) rather than the whole audit.
func doctorOptions(profilePath string) (doctor.Options, error) {
	if profilePath != "" {
		prof, err := config.Load(profilePath)
		if err != nil {
			return doctor.Options{}, err
		}
		return doctor.Options{ChargeLimitTarget: prof.Battery.ChargeLimit}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return doctor.Options{}, nil
	}
	path := filepath.Join(home, ".config", "noglass", "profile.yaml")
	if _, err := os.Stat(path); err != nil {
		return doctor.Options{}, nil
	}
	prof, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: ignoring %s for charge-limit target: %v\n", path, err)
		return doctor.Options{}, nil
	}
	return doctor.Options{ChargeLimitTarget: prof.Battery.ChargeLimit}, nil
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
