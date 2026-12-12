package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/power"
	"github.com/vaclavik-xyz/noglass/internal/system"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
)

func newApplyCmd() *cobra.Command {
	var (
		profilePath      string
		dryRun           bool
		hostname         string
		tailscaleAuthKey string
	)

	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Converge this Mac to match a declarative noglass YAML profile",
		RunE: func(cmd *cobra.Command, args []string) error {
			var (
				prof *config.Profile
				err  error
			)
			if profilePath != "" {
				prof, err = config.Load(profilePath)
				if err != nil {
					return err
				}
			} else {
				prof = config.DefaultProfile()
			}

			if hostname != "" {
				prof.Hostname = hostname
				if prof.Network.Tailscale.Hostname == "" {
					prof.Network.Tailscale.Hostname = hostname
				}
				if err := prof.Validate(); err != nil {
					return err
				}
			}
			if tailscaleAuthKey == "" {
				tailscaleAuthKey = os.Getenv("NOGLASS_TS_AUTHKEY")
			}
			if tailscaleAuthKey == "" {
				tailscaleAuthKey = os.Getenv("TS_AUTHKEY")
			}
			if tailscaleAuthKey != "" {
				prof.Network.Tailscale.AuthKey = tailscaleAuthKey
			}

			r := execx.NewOSRunner(dryRun)
			if !dryRun && !r.IsRoot() {
				return fmt.Errorf("noglass apply requires root privileges (re-run with sudo, or use --dry-run to preview)")
			}

			ctx := cmd.Context()
			modeLabel := "APPLY"
			if dryRun {
				modeLabel = "DRY-RUN"
			}
			fmt.Printf("[%s] profile=%q\n", modeLabel, prof.Name)

			var (
				allChanges []string
				warnings   []string
			)

			// Order matters for headless survivability:
			// 1. Hostname -> 2. SSH -> 3. Tailscale -> 4. Power -> 5. Battery (fails the run at the end) -> 6. Debloat (best-effort)
			if ch, err := system.ApplyHostname(ctx, r, prof.Hostname); err != nil {
				return err
			} else {
				allChanges = append(allChanges, ch...)
			}

			if ch, err := system.ApplySSH(ctx, r, prof.System.SSH); err != nil {
				return err
			} else {
				allChanges = append(allChanges, ch...)
			}

			if ch, err := tailscale.Apply(ctx, r, prof.Network.Tailscale); err != nil {
				return err
			} else {
				allChanges = append(allChanges, ch...)
			}

			if ch, err := power.Apply(ctx, r, prof.Power); err != nil {
				return err
			} else {
				allChanges = append(allChanges, ch...)
			}

			// A requested charge limit that could not be enforced fails the
			// run (after the remaining steps), so the profile never looks
			// converged while the battery charges to 100%.
			var batteryErr error
			if msg, err := battery.ApplyLimit(ctx, r, prof.Battery.ChargeLimit); err != nil {
				batteryErr = err
			} else if msg != "" {
				allChanges = append(allChanges, msg)
			}

			ch, err := system.ApplyDebloat(ctx, r, prof.System.Debloat)
			if err != nil {
				// ApplyDebloat runs every step and joins failures; report each
				// on its own line next to the steps that did succeed.
				for _, line := range strings.Split(err.Error(), "\n") {
					warnings = append(warnings, "debloat: "+line)
				}
			}
			allChanges = append(allChanges, ch...)

			fmt.Println("\nSummary:")
			for _, c := range allChanges {
				fmt.Printf("  • %s\n", c)
			}
			if len(warnings) > 0 {
				fmt.Println("\nWarnings (non-fatal):")
				for _, w := range warnings {
					fmt.Printf("  ! %s\n", w)
				}
			}

			if dryRun {
				fmt.Println("\nPlanned commands/writes (not executed, secrets redacted):")
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
			}

			if batteryErr != nil {
				fmt.Println("\nNOT APPLIED:")
				fmt.Printf("  ✗ battery.charge_limit=%d%%: %v\n", prof.Battery.ChargeLimit, batteryErr)
				return fmt.Errorf("battery.charge_limit=%d%% was not applied: %w", prof.Battery.ChargeLimit, batteryErr)
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&profilePath, "file", "f", "", "path to YAML profile (defaults to built-in base-slabtop)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview planned changes without modifying the host")
	cmd.Flags().StringVar(&hostname, "hostname", "", "override ComputerName/HostName/LocalHostName")
	cmd.Flags().StringVar(&tailscaleAuthKey, "tailscale-authkey", "", "Tailscale pre-auth key (also reads NOGLASS_TS_AUTHKEY / TS_AUTHKEY)")
	return cmd
}
