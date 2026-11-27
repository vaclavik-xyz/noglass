package cli

import (
	"fmt"
	"os"

	"github.com/vaclavik-xyz/noglass/internal/bootstrap"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/spf13/cobra"
)

func newBootstrapCmd() *cobra.Command {
	var (
		opts   bootstrap.Options
		dryRun bool
	)

	cmd := &cobra.Command{
		Use:   "bootstrap <user@host>",
		Short: "Provision a new headless MacBook remotely over SSH from this machine",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Target = args[0]
			if opts.TailscaleAuthKey == "" {
				opts.TailscaleAuthKey = os.Getenv("NOGLASS_TS_AUTHKEY")
			}
			if opts.TailscaleAuthKey == "" {
				opts.TailscaleAuthKey = os.Getenv("TS_AUTHKEY")
			}
			if opts.AgentToken == "" {
				opts.AgentToken = os.Getenv("NOGLASS_AGENT_TOKEN")
			}

			r := execx.NewOSRunner(dryRun)
			res, err := bootstrap.Run(cmd.Context(), r, opts)
			for _, s := range res.Steps {
				fmt.Printf("  • %s\n", s)
			}
			if res.GeneratedAgentToken != "" && !dryRun {
				fmt.Printf("\nGenerated agent token for %s:\n  export NOGLASS_AGENT_TOKEN=%s\n", opts.Target, res.GeneratedAgentToken)
			}
			if dryRun {
				fmt.Println("\nPlanned remote actions (not executed, secrets redacted):")
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
			}
			return err
		},
	}

	cmd.Flags().StringVarP(&opts.ProfilePath, "file", "f", "", "path to YAML profile to apply on remote node (required)")
	_ = cmd.MarkFlagRequired("file")
	cmd.Flags().IntVarP(&opts.Port, "port", "p", 0, "SSH port")
	cmd.Flags().StringVarP(&opts.IdentityFile, "identity", "i", "", "SSH private key path")
	cmd.Flags().StringVar(&opts.BinaryPath, "binary", "", "path to noglass binary matching remote arch (defaults to current binary)")
	cmd.Flags().StringVar(&opts.Hostname, "hostname", "", "set hostname on the remote MacBook")
	cmd.Flags().StringVar(&opts.TailscaleAuthKey, "tailscale-authkey", "", "Tailscale pre-auth key (also reads NOGLASS_TS_AUTHKEY / TS_AUTHKEY)")
	cmd.Flags().BoolVar(&opts.InstallAgent, "install-agent", true, "install and start persistent noglass agent LaunchDaemon on the remote node")
	cmd.Flags().StringVar(&opts.AgentToken, "agent-token", "", "bearer token for remote agent (auto-generated if omitted)")
	cmd.Flags().BoolVar(&opts.SkipDoctor, "skip-doctor", false, "skip running noglass doctor after apply")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print SSH/SCP plan without touching the remote host")
	return cmd
}
