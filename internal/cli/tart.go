package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/tart"
	"github.com/spf13/cobra"
)

func newTartCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tart",
		Short: "Manage headless Apple Silicon Tart VMs (CI runners, isolated dev boxes, sandboxes)",
	}

	var asJSON bool
	statusCmd := &cobra.Command{
		Use:     "status",
		Aliases: []string{"list", "ls"},
		Short:   "List local Tart VMs and Apple EULA macOS guest capacity",
		RunE: func(cmd *cobra.Command, args []string) error {
			st := tart.Inspect(cmd.Context(), execx.NewOSRunner(true))
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(st)
			}
			if !st.Installed {
				fmt.Println("Tart is not installed. Install via: brew install cirruslabs/cli/tart")
				return nil
			}
			fmt.Printf("Tart VMs: %d total | %d running (%d/%d macOS, %d Linux)\n",
				st.TotalVMs, st.RunningVMs, st.RunningMacOSVMs, st.MaxMacOSVMs, st.RunningLinuxVMs)
			if len(st.VMs) == 0 {
				return nil
			}
			fmt.Println("────────────────────────────────────────────────────────────────────────")
			fmt.Printf("%-24s %-8s %-10s %-16s %s\n", "NAME", "OS", "STATE", "IP", "DISK")
			for _, vm := range st.VMs {
				state := "stopped"
				if vm.Running {
					state = "running"
				}
				ip := vm.IP
				if ip == "" {
					ip = "—"
				}
				fmt.Printf("%-24s %-8s %-10s %-16s %d/%d GB\n", vm.Name, vm.OS, state, ip, vm.SizeGB, vm.DiskGB)
			}
			return nil
		},
	}
	statusCmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")

	var (
		cpuCores int
		memoryMB int
		dryRun   bool
	)
	cloneCmd := &cobra.Command{
		Use:   "clone <oci-or-local-image> <vm-name>",
		Short: "Clone a base image into a new Tart VM and optionally set CPU/RAM",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(dryRun)
			if err := tart.Clone(cmd.Context(), r, args[0], args[1]); err != nil {
				return err
			}
			if cpuCores > 0 || memoryMB > 0 {
				if err := tart.SetResources(cmd.Context(), r, args[1], cpuCores, memoryMB); err != nil {
					return err
				}
			}
			if dryRun {
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
				return nil
			}
			fmt.Printf("Cloned %s -> %s\n", args[0], args[1])
			return nil
		},
	}
	cloneCmd.Flags().IntVar(&cpuCores, "cpu", 0, "vCPU count to assign after cloning")
	cloneCmd.Flags().IntVar(&memoryMB, "memory", 0, "RAM in MB to assign after cloning (e.g. 8192)")
	cloneCmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview planned commands")

	startCmd := &cobra.Command{
		Use:   "start <vm-name>",
		Short: "Start a Tart VM detached in headless mode (--no-graphics)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(dryRun)
			if err := tart.StartHeadless(cmd.Context(), r, args[0], tart.AppleEULAMaxMacOSVMs); err != nil {
				return err
			}
			if dryRun {
				for _, act := range r.Actions() {
					fmt.Printf("  $ %s\n", act)
				}
				return nil
			}
			fmt.Printf("Started headless Tart VM %s\n", args[0])
			return nil
		},
	}
	startCmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview planned commands")

	stopCmd := &cobra.Command{
		Use:   "stop <vm-name>",
		Short: "Gracefully stop a running Tart VM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(dryRun)
			if err := tart.Stop(cmd.Context(), r, args[0]); err != nil {
				return err
			}
			fmt.Printf("Stopped Tart VM %s\n", args[0])
			return nil
		},
	}
	stopCmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview planned commands")

	deleteCmd := &cobra.Command{
		Use:   "delete <vm-name>",
		Short: "Delete a Tart VM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := execx.NewOSRunner(dryRun)
			if err := tart.Delete(cmd.Context(), r, args[0]); err != nil {
				return err
			}
			fmt.Printf("Deleted Tart VM %s\n", args[0])
			return nil
		},
	}
	deleteCmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview planned commands")

	cmd.AddCommand(statusCmd, cloneCmd, startCmd, stopCmd, deleteCmd)
	return cmd
}
