package cli

import (
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
	"github.com/vaclavik-xyz/noglass/internal/web"
	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	var (
		listenAddr     string
		dashboardToken string
		agentPort      int
		token          string
		tag            string
		nodesCSV       string
		allOS          bool
		interval       time.Duration
		hwFormat       string
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the embedded Fleet Control Plane Web Dashboard",
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				token = os.Getenv("NOGLASS_AGENT_TOKEN")
			}
			if dashboardToken == "" {
				dashboardToken = os.Getenv("NOGLASS_DASHBOARD_TOKEN")
			}
			var names []string
			if strings.TrimSpace(nodesCSV) != "" {
				for _, n := range strings.Split(nodesCSV, ",") {
					if t := strings.TrimSpace(n); t != "" {
						names = append(names, t)
					}
				}
			}

			hwFmt, err := resolveHardwareFormat(hwFormat)
			if err != nil {
				return err
			}
			mgr := fleet.NewManager(fleet.Options{
				AgentPort:  agentPort,
				Token:      token,
				Tag:        tag,
				Names:      names,
				AllOS:      allOS,
				WithDoctor: true,

				HardwareFormat: hwFmt,
			}, execx.NewOSRunner(true))

			logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
			srv, err := web.NewServer(web.Options{
				ListenAddr:     listenAddr,
				PollInterval:   interval,
				Version:        Version,
				DashboardToken: dashboardToken,
			}, mgr, logger)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.Run(ctx)
		},
	}

	cmd.Flags().StringVar(&listenAddr, "listen", "127.0.0.1:8742", "address to serve the Web Dashboard on")
	cmd.Flags().StringVar(&dashboardToken, "dashboard-token", "", "auth password/bearer token required when binding outside loopback (or NOGLASS_DASHBOARD_TOKEN)")
	cmd.Flags().IntVar(&agentPort, "agent-port", agent.DefaultPort, "noglass agent HTTP port on fleet nodes")
	cmd.Flags().StringVar(&token, "token", "", "bearer token for agent mutating actions (or NOGLASS_AGENT_TOKEN)")
	cmd.Flags().StringVar(&tag, "tag", "", "filter Tailscale peers by ACL tag")
	cmd.Flags().StringVar(&nodesCSV, "nodes", "", "comma-separated hostnames to include")
	cmd.Flags().BoolVar(&allOS, "all-os", false, "include non-macOS Tailscale peers")
	cmd.Flags().DurationVar(&interval, "interval", 10*time.Second, "SSE refresh interval")
	addHardwareFormatFlag(cmd, &hwFormat)
	return cmd
}
