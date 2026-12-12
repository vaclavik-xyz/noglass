package cli

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/spf13/cobra"
)

func newAgentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Run or install the persistent noglass node agent (HTTP/SSE API + Smart UPS watchdog)",
	}

	cmd.AddCommand(
		newAgentRunCmd(),
		newAgentInstallCmd(),
		newAgentUninstallCmd(),
	)
	return cmd
}

func newAgentRunCmd() *cobra.Command {
	var (
		profilePath         string
		listenAddr          string
		token               string
		interval            time.Duration
		allowNonTailnet     bool
		allowInsecureNoAuth bool
		dryRun              bool
	)

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the node agent in the foreground (HTTP/SSE API + Smart UPS watchdog)",
		RunE: func(cmd *cobra.Command, args []string) error {
			prof := config.DefaultProfile()
			chargeTarget := 0 // only an explicit profile sets the doctor target
			if profilePath != "" {
				var err error
				prof, err = config.Load(profilePath)
				if err != nil {
					return err
				}
				chargeTarget = prof.Battery.ChargeLimit
			}
			if token == "" {
				token = os.Getenv("NOGLASS_AGENT_TOKEN")
			}

			r := execx.NewOSRunner(dryRun)
			logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
			srv, err := agent.NewServer(agent.Options{
				ListenAddr:          listenAddr,
				Token:               token,
				AllowInsecureNoAuth: allowInsecureNoAuth,
				AllowNonTailnet:     allowNonTailnet,
				Version:             Version,
				PollInterval:        interval,
				UPSConfig:           prof.Battery.UPSMode,
				MaxMacOSVMs:         prof.Workloads.Tart.MaxMacOSVM,
				ChargeLimitTarget:   chargeTarget,
			}, r, logger)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.Run(ctx)
		},
	}

	cmd.Flags().StringVarP(&profilePath, "file", "f", "", "YAML profile providing UPS thresholds and Tart limits")
	cmd.Flags().StringVar(&listenAddr, "listen", fmt.Sprintf(":%d", agent.DefaultPort), "address to bind the node agent API")
	cmd.Flags().StringVar(&token, "token", "", "bearer token for mutating POST actions (or NOGLASS_AGENT_TOKEN)")
	cmd.Flags().DurationVar(&interval, "interval", 15*time.Second, "telemetry & Smart UPS polling interval")
	cmd.Flags().BoolVar(&allowInsecureNoAuth, "insecure-no-auth", false, "allow mutating endpoints without a bearer token (dev only)")
	cmd.Flags().BoolVar(&allowNonTailnet, "allow-non-tailnet", false, "allow HTTP requests from non-Tailscale IPs (dev only)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "prevent mutating actions (shutdown/reboot/limit) from executing")
	return cmd
}

func newAgentInstallCmd() *cobra.Command {
	var (
		binPath     string
		profilePath string
		listenAddr  string
		token       string
		dryRun      bool
	)

	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install and start noglass agent as a pre-login LaunchDaemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				token = os.Getenv("NOGLASS_AGENT_TOKEN")
			}
			generated := false
			if token == "" {
				var err error
				token, err = agent.GenerateToken()
				if err != nil {
					return err
				}
				generated = true
			}

			r := execx.NewOSRunner(dryRun)
			if !dryRun && !r.IsRoot() {
				return fmt.Errorf("installing LaunchDaemon requires sudo (or pass --dry-run)")
			}
			if err := agent.InstallDaemon(cmd.Context(), r, binPath, profilePath, listenAddr, token); err != nil {
				return err
			}
			if dryRun {
				fmt.Println("Planned agent LaunchDaemon install (not executed):")
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
				return nil
			}
			fmt.Printf("Installed and started %s (%s)\n", agent.AgentLabel, agent.AgentPlistPath)
			if generated {
				fmt.Printf("Generated NOGLASS_AGENT_TOKEN=%s (save this on your control machine)\n", token)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&binPath, "binary", "/usr/local/libexec/noglass/noglass", "path to root-owned noglass binary")
	cmd.Flags().StringVarP(&profilePath, "file", "f", "", "absolute path to YAML profile for UPS watchdog")
	cmd.Flags().StringVar(&listenAddr, "listen", fmt.Sprintf(":%d", agent.DefaultPort), "address for the agent to listen on")
	cmd.Flags().StringVar(&token, "token", "", "bearer token stored in mode-0600 LaunchDaemon plist (auto-generated if omitted)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview LaunchDaemon install without writing files")
	return cmd
}

func newAgentUninstallCmd() *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the noglass agent LaunchDaemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(dryRun)
			if !dryRun && !r.IsRoot() {
				return fmt.Errorf("uninstalling LaunchDaemon requires sudo (or pass --dry-run)")
			}
			if err := agent.UninstallDaemon(cmd.Context(), r); err != nil {
				return err
			}
			if dryRun {
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
				return nil
			}
			fmt.Printf("Removed %s\n", agent.AgentPlistPath)
			return nil
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview uninstall commands")
	return cmd
}
