package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/display"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
	"github.com/vaclavik-xyz/noglass/internal/tui"
)

func newFleetCmd() *cobra.Command {
	var (
		agentPort int
		token     string
		tag       string
		nodesCSV  string
		allOS     bool
		once      bool
		asJSON    bool
		interval  time.Duration
		inventory string
		transport string
		sshExtra  string
		pollTO    time.Duration
		hwFormat  string
	)

	makeManager := func(withDoctor bool) (*fleet.Manager, error) {
		if token == "" {
			token = os.Getenv("NOGLASS_AGENT_TOKEN")
		}
		var names []string
		if strings.TrimSpace(nodesCSV) != "" {
			for _, n := range strings.Split(nodesCSV, ",") {
				if t := strings.TrimSpace(n); t != "" {
					names = append(names, t)
				}
			}
		}
		var inv []fleet.InventoryNode
		if inventory != "" {
			var err error
			if inv, err = fleet.LoadInventory(inventory); err != nil {
				return nil, fmt.Errorf("inventory: %w", err)
			}
		}
		hwFmt, err := resolveHardwareFormat(hwFormat)
		if err != nil {
			return nil, err
		}
		switch transport {
		case "", "auto", "agent", "ssh":
		default:
			return nil, fmt.Errorf("--transport must be auto, agent or ssh")
		}
		return fleet.NewManager(fleet.Options{
			AgentPort:  agentPort,
			Token:      token,
			Tag:        tag,
			Names:      names,
			AllOS:      allOS,
			WithDoctor: withDoctor,
			Inventory:  inv,
			Transport:  transport,
			SSHExtra:   sshExtra,

			HardwareFormat: hwFmt,
		}, execx.NewOSRunner(true)), nil
	}

	cmd := &cobra.Command{
		Use:     "fleet",
		Aliases: []string{"top"},
		Short:   "Monitor and control your Tailscale Mac fleet (interactive TUI or --once/--json)",
		RunE: func(cmd *cobra.Command, args []string) error {
			mgr, err := makeManager(true)
			if err != nil {
				return err
			}
			// ssh probes are slower than agent HTTP calls; give them room.
			if pollTO <= 0 {
				pollTO = 5 * time.Second
				if inventory != "" || transport == "ssh" || transport == "auto" {
					pollTO = 45 * time.Second
				}
			}

			if once || asJSON {
				ctx, cancel := context.WithTimeout(cmd.Context(), pollTO)
				defer cancel()
				snap, err := mgr.Poll(ctx)
				if err != nil {
					return err
				}
				if asJSON {
					enc := json.NewEncoder(os.Stdout)
					enc.SetIndent("", "  ")
					return enc.Encode(snap)
				}
				printFleetTable(snap)
				return nil
			}

			return tui.Run(mgr, tui.Options{Interval: interval, PollTimeout: pollTO})
		},
	}

	cmd.PersistentFlags().IntVar(&agentPort, "agent-port", agent.DefaultPort, "noglass agent HTTP port on fleet nodes")
	cmd.PersistentFlags().StringVar(&token, "token", "", "bearer token for agent mutating actions (or NOGLASS_AGENT_TOKEN)")
	cmd.Flags().StringVar(&tag, "tag", "", "filter Tailscale peers by ACL tag (e.g. tag:noglass)")
	cmd.Flags().StringVar(&nodesCSV, "nodes", "", "comma-separated hostnames to include (e.g. neptun,merkur)")
	cmd.Flags().BoolVar(&allOS, "all-os", false, "include non-macOS Tailscale peers")
	addHardwareFormatFlag(cmd, &hwFormat)
	cmd.Flags().BoolVar(&once, "once", false, "print a single static fleet table and exit")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output fleet snapshot as JSON and exit")
	cmd.Flags().DurationVar(&interval, "interval", 30*time.Second, "TUI auto-refresh interval")
	cmd.PersistentFlags().StringVar(&inventory, "inventory", "", "TSV inventory (name ip user os role managed [headless]); shows exactly these machines, reached by ssh alias")
	cmd.PersistentFlags().StringVar(&transport, "transport", "", "auto (agent, then ssh), agent or ssh; default agent, or auto with --inventory")
	cmd.Flags().StringVar(&sshExtra, "ssh-extra", "", "shell command run on each node over ssh; its output lines are shown as drift findings")
	cmd.Flags().DurationVar(&pollTO, "poll-timeout", 0, "upper bound for one poll of all nodes (default 5s, 45s with ssh)")

	// Subcommand: noglass fleet doctor <node>
	doctorSub := &cobra.Command{
		Use:   "doctor <node>",
		Short: "Run survivability audit remotely on a Tailscale node via its noglass agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mgr, err := makeManager(true)
			if err != nil {
				return err
			}
			rep, err := mgr.DoctorNode(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			printDoctorReport(*rep)
			return nil
		},
	}

	// Subcommand: noglass fleet limit <node> <percent>
	limitSub := &cobra.Command{
		Use:   "limit <node> <percent>",
		Short: "Set SMC battery charge limit remotely on a MacBook node",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pct, err := strconv.Atoi(args[1])
			if err != nil || pct < 20 || pct > 100 {
				return fmt.Errorf("percent must be 20..100")
			}
			mgr, err := makeManager(false)
			if err != nil {
				return err
			}
			msg, err := mgr.SetBatteryLimit(cmd.Context(), args[0], pct)
			if err != nil {
				return err
			}
			fmt.Printf("[%s] %s\n", args[0], msg)
			return nil
		},
	}

	// Subcommand: noglass fleet reboot <node> [--auth]
	var authRestart bool
	rebootSub := &cobra.Command{
		Use:   "reboot <node>",
		Short: "Trigger remote reboot (or FileVault authrestart with --auth) via node agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mgr, err := makeManager(false)
			if err != nil {
				return err
			}
			mode, err := mgr.RebootNode(cmd.Context(), args[0], authRestart)
			if err != nil {
				return err
			}
			fmt.Printf("[%s] reboot accepted (%s)\n", args[0], mode)
			return nil
		},
	}
	rebootSub.Flags().BoolVar(&authRestart, "auth", false, "use `fdesetup authrestart` to bypass FileVault pre-boot prompt")

	// Subcommand: noglass fleet display <node> <on|off>
	var (
		dispW   int
		dispH   int
		dispVNC bool
	)
	displaySub := &cobra.Command{
		Use:   "display <node> <on|off>",
		Short: "Toggle an on-demand virtual display on a remote node via agent + gui-helper",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			mgr, err := makeManager(false)
			if err != nil {
				return err
			}
			if err := mgr.SetDisplay(cmd.Context(), args[0], args[1], display.Spec{
				Width:     dispW,
				Height:    dispH,
				RefreshHz: 60,
				HiDPI:     true,
			}, dispVNC); err != nil {
				return err
			}
			fmt.Printf("[%s] virtual display -> %s\n", args[0], args[1])
			return nil
		},
	}
	displaySub.Flags().IntVar(&dispW, "width", 1920, "virtual display width")
	displaySub.Flags().IntVar(&dispH, "height", 1080, "virtual display height")
	displaySub.Flags().BoolVar(&dispVNC, "screen-sharing", true, "also ensure Screen Sharing (VNC) is enabled when turning on")

	cmd.AddCommand(doctorSub, limitSub, rebootSub, displaySub)
	return cmd
}

func printFleetTable(snap fleet.Snapshot) {
	fmt.Printf("noglass fleet — %d node(s) (%d online, %d agent ready, %d on battery, %d doctor FAIL)\n",
		snap.Summary.Total, snap.Summary.Online, snap.Summary.AgentReady, snap.Summary.OnBattery, snap.Summary.FailingChecks)
	fmt.Println("──────────────────────────────────────────────────────────────────────────────────────────")
	fmt.Printf("%-18s %-8s %-22s %-15s %-12s %-21s %-10s %-10s %s\n", "NODE", "ROLE", "DEVICE", "TAILSCALE IP", "STATE", "BATTERY", "BATT AGE", "DOCTOR", "DETAIL")
	for _, n := range snap.Nodes {
		state := "offline"
		switch {
		case n.Peer.Online && n.Via != "":
			state = fmt.Sprintf("%s %dms", n.Via, n.LatencyMs)
		case n.Peer.Online:
			state = "unreachable"
		}
		batt, age, doc, detail := "—", "—", "—", n.AgentError
		device := n.HardwareLabel
		if device == "" {
			device = "—"
		}
		if st := n.Snapshot; st != nil {
			if st.Battery.Present {
				batt = fmt.Sprintf("%d%% (%s)", st.Battery.Percent, st.Battery.EffectiveLimit().Short())
				if st.BatteryTrend != nil {
					age = st.BatteryTrend.Short()
				}
			} else {
				batt = "desktop (AC)"
			}
			detail = "macOS " + st.Host.MacOSVersion
		} else if n.NoNoglass && n.Via != "" {
			detail = "noglass not installed"
		} else if n.StatusErr {
			detail = "noglass status failed"
		}
		if n.Doctor != nil {
			doc = fmt.Sprintf("%dP/%dW/%dF", n.Doctor.Passed, n.Doctor.Warned, n.Doctor.Failed)
		}
		if len(n.Extra) > 0 {
			detail += fmt.Sprintf(" • %d drift", len(n.Extra))
		}
		role := n.Role
		if role == "" {
			role = "—"
		}
		fmt.Printf("%-18s %-8s %-22s %-15s %-12s %-21s %-10s %-10s %s\n", n.Name, role, device, n.Peer.IPv4, state, batt, age, doc, detail)
		for _, e := range n.Extra {
			fmt.Printf("%18s   %s\n", "", e)
		}
	}
}
