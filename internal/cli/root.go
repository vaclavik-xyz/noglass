package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// Version is overridden at build time via -ldflags.
var Version = "v0.1.0-dev"

// NewRootCmd creates the root `noglass` CLI command.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "noglass",
		Short: "Turn screenless MacBooks (slabtops) into reliable headless compute nodes",
		Long: `noglass is a single-binary Go toolkit for provisioning, hardening, and auditing
headless MacBooks and Apple Silicon Macs (power/clamshell, SMC battery limits,
Tailscale system LaunchDaemon, SSH hardening, and remote SSH bootstrap).`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
	}

	root.AddCommand(
		newStatusCmd(),
		newDoctorCmd(),
		newApplyCmd(),
		newBootstrapCmd(),
		newBatteryCmd(),
		newAgentCmd(),
		newFleetCmd(),
		newServeCmd(),
		newDisplayCmd(),
		newGUIHelperCmd(),
		newTartCmd(),
	)

	return root
}

// Execute runs the root CLI and prints errors to stderr.
func Execute() error {
	cmd := NewRootCmd()
	if err := cmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return err
	}
	return nil
}
