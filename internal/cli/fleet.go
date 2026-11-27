package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/display"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
	"github.com/vaclavik-xyz/noglass/internal/tui"
	"github.com/spf13/cobra"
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
	)

	makeManager := func(withDoctor bool) *fleet.Manager {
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
		return fleet.NewManager(fleet.Options{
			AgentPort:  agentPort,
			Token:      token,
			Tag:        tag,
			Names:      names,
			AllOS:      allOS,
			WithDoctor: withDoctor,
		}, execx.NewOSRunner(true))
	}

	cmd := &cobra.Command{
		Use:     "fleet",
		Aliases: []string{"top"},
		Short:   "Monitor and control your Tailscale Mac fleet (interactive TUI or --once/--json)",
		RunE: func(cmd *cobra.Command, args []string) error {
			mgr := makeManager(true)

			if once || asJSON {
				snap, err := mgr.Poll(cmd.Context())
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

			return tui.Run(mgr, interval)
		},
	}

	cmd.PersistentFlags().IntVar(&agentPort, "agent-port", agent.DefaultPort, "noglass agent HTTP port on fleet nodes")
	cmd.PersistentFlags().StringVar(&token, "token", "", "bearer token for agent mutating actions (or NOGLASS_AGENT_TOKEN)")
	cmd.Flags().StringVar(&tag, "tag", "", "filter Tailscale peers by ACL tag (e.g. tag:noglass)")
	cmd.Flags().StringVar(&nodesCSV, "nodes", "", "comma-separated hostnames to include (e.g. neptun,merkur)")
	cmd.Flags().BoolVar(&allOS, "all-os", false, "include non-macOS Tailscale peers")
	cmd.Flags().BoolVar(&once, "once", false, "print a single static fleet table and exit")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output fleet snapshot as JSON and exit")
	cmd.Flags().DurationVar(&interval, "interval", 10*time.Second, "TUI auto-refresh interval")

	// Subcommand: noglass fleet doctor <node>
	doctorSub := &cobra.Command{
		Use:   "doctor <node>",
		Short: "Run survivability audit remotely on a Tailscale node via its noglass agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mgr := makeManager(true)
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
			mgr := makeManager(false)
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
			mgr := makeManager(false)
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
			mgr := makeManager(false)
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
	fmt.Printf("%-18s %-15s %-12s %-18s %-12s %s\n", "NODE", "TAILSCALE IP", "STATE", "BATTERY / UPS", "DOCTOR", "DETAIL")
	for _, n := range snap.Nodes {
		state := "offline"
		if n.AgentReachable {
			state = fmt.Sprintf("agent %dms", n.LatencyMs)
		} else if n.Peer.Online {
			state = "ts-only"
		}
		batt := "—"
		doc := "—"
		detail := n.AgentError
		if n.AgentReachable && n.Snapshot != nil {
			st := n.Snapshot
			if st.Battery.Present {
				lim := "no-cap"
				if st.Battery.ChargeLimitPct > 0 {
					lim = fmt.Sprintf("cap %d%%", st.Battery.ChargeLimitPct)
				}
				batt = fmt.Sprintf("%d%% (%s)", st.Battery.Percent, lim)
			} else {
				batt = "desktop (AC)"
			}
			detail = fmt.Sprintf("%s • macOS %s • %.0fGB", st.Host.CPU, st.Host.MacOSVersion, st.Host.MemoryGB)
		}
		if n.Doctor != nil {
			doc = fmt.Sprintf("%dP/%dW/%dF", n.Doctor.Passed, n.Doctor.Warned, n.Doctor.Failed)
		}
		fmt.Printf("%-18s %-15s %-12s %-18s %-12s %s\n",
			n.Peer.HostName, n.Peer.IPv4, state, batt, doc, detail)
	}
}
