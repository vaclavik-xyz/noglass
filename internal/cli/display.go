package cli

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/vaclavik-xyz/noglass/internal/display"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/spf13/cobra"
)

func newDisplayCmd() *cobra.Command {
	var socketPath string

	cmd := &cobra.Command{
		Use:   "display",
		Short: "Control on-demand macOS virtual displays (CGVirtualDisplay) and Screen Sharing",
	}
	cmd.PersistentFlags().StringVar(&socketPath, "socket", display.DefaultSocketPath, "gui-helper Unix socket path")

	var asJSON bool
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show virtual display and gui-helper status",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := display.NewClient(socketPath).Status(cmd.Context())
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(st)
			}
			if err != nil {
				fmt.Printf("gui-helper : NOT running (%s)\n", socketPath)
				fmt.Println("hint       : run `noglass gui-helper install` inside an Aqua GUI session")
				return nil
			}
			fmt.Printf("gui-helper       : running (%s)\n", st.SocketPath)
			fmt.Printf("CGVirtualDisplay : available=%v\n", st.Available)
			fmt.Printf("Screen Sharing   : running=%v\n", st.ScreenSharingActive)
			if st.Active != nil {
				fmt.Printf("Active Display   : id=%d (%dx%d@%dHz, HiDPI=%v)\n",
					st.Active.DisplayID, st.Active.Spec.Width, st.Active.Spec.Height, st.Active.Spec.RefreshHz, st.Active.Spec.HiDPI)
			} else {
				fmt.Println("Active Display   : none")
			}
			return nil
		},
	}
	statusCmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")

	var (
		width         int
		height        int
		refresh       int
		hidpi         bool
		name          string
		screenSharing bool
	)
	onCmd := &cobra.Command{
		Use:   "on",
		Short: "Create an on-demand CGVirtualDisplay via gui-helper",
		RunE: func(cmd *cobra.Command, args []string) error {
			active, err := display.NewClient(socketPath).TurnOn(cmd.Context(), display.Spec{
				Width:     width,
				Height:    height,
				RefreshHz: refresh,
				HiDPI:     hidpi,
				Name:      name,
			})
			if err != nil {
				return err
			}
			fmt.Printf("Virtual display active: id=%d (%dx%d@%dHz, HiDPI=%v)\n",
				active.DisplayID, active.Spec.Width, active.Spec.Height, active.Spec.RefreshHz, active.Spec.HiDPI)
			if screenSharing {
				if err := display.SetScreenSharing(cmd.Context(), execx.NewOSRunner(false), true); err != nil {
					fmt.Fprintf(os.Stderr, "warning: could not enable Screen Sharing (needs sudo): %v\n", err)
				}
			}
			return nil
		},
	}
	onCmd.Flags().IntVar(&width, "width", 1920, "logical width in pixels")
	onCmd.Flags().IntVar(&height, "height", 1080, "logical height in pixels")
	onCmd.Flags().IntVar(&refresh, "refresh", 60, "refresh rate in Hz")
	onCmd.Flags().BoolVar(&hidpi, "hidpi", true, "enable HiDPI Retina scaling")
	onCmd.Flags().StringVar(&name, "name", "noglass Virtual Display", "virtual display name")
	onCmd.Flags().BoolVar(&screenSharing, "screen-sharing", false, "also enable Apple Screen Sharing (VNC)")

	offCmd := &cobra.Command{
		Use:   "off",
		Short: "Destroy the active virtual display",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := display.NewClient(socketPath).TurnOff(cmd.Context()); err != nil {
				return err
			}
			fmt.Println("Virtual display destroyed.")
			return nil
		},
	}

	cmd.AddCommand(statusCmd, onCmd, offCmd)
	return cmd
}

func newGUIHelperCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gui-helper",
		Short: "Run or install the Aqua-session LaunchAgent backing on-demand virtual displays",
	}

	var socketPath string
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Run gui-helper in the foreground inside the current Aqua GUI session",
		RunE: func(cmd *cobra.Command, args []string) error {
			logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
			srv := display.NewHelperServer(socketPath, display.NewBackend(), execx.NewOSRunner(true), logger)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.Run(ctx)
		},
	}
	runCmd.Flags().StringVar(&socketPath, "socket", display.DefaultSocketPath, "Unix socket path")

	var (
		binPath string
		dryRun  bool
	)
	installCmd := &cobra.Command{
		Use:   "install",
		Short: "Install and load gui-helper as an Aqua LaunchAgent for the current user",
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(dryRun)
			plistPath, err := display.InstallLaunchAgent(cmd.Context(), r, binPath, socketPath)
			if err != nil {
				return err
			}
			if dryRun {
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
				return nil
			}
			fmt.Printf("Installed and started %s (%s)\n", display.HelperLabel, plistPath)
			return nil
		},
	}
	installCmd.Flags().StringVar(&binPath, "binary", "/usr/local/bin/noglass", "path to noglass binary")
	installCmd.Flags().StringVar(&socketPath, "socket", display.DefaultSocketPath, "Unix socket path")
	installCmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview LaunchAgent installation")

	cmd.AddCommand(runCmd, installCmd)
	return cmd
}
