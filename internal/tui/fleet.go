package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/vaclavik-xyz/noglass/internal/doctor"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
)

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("86"))
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	passStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	warnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	failStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true)
	selStyle   = lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	boxStyle   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("238")).Padding(0, 1)
)

type pollMsg struct {
	snap fleet.Snapshot
	err  error
}

type tickMsg time.Time

type model struct {
	mgr      *fleet.Manager
	interval time.Duration
	snap     fleet.Snapshot
	err      error
	cursor   int
	loading  bool
	width    int
	height   int
}

// Run launches the interactive Bubble Tea fleet monitor.
func Run(mgr *fleet.Manager, interval time.Duration) error {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	m := model{
		mgr:      mgr,
		interval: interval,
		loading:  true,
	}
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.doPoll(), m.scheduleTick())
}

func (m model) doPoll() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		snap, err := m.mgr.Poll(ctx)
		return pollMsg{snap: snap, err: err}
	}
}

func (m model) scheduleTick() tea.Cmd {
	return tea.Tick(m.interval, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.snap.Nodes)-1 {
				m.cursor++
			}
		case "r":
			m.loading = true
			return m, m.doPoll()
		}
	case tickMsg:
		m.loading = true
		return m, tea.Batch(m.doPoll(), m.scheduleTick())
	case pollMsg:
		m.loading = false
		m.err = msg.err
		if msg.err == nil {
			m.snap = msg.snap
			if m.cursor >= len(m.snap.Nodes) && len(m.snap.Nodes) > 0 {
				m.cursor = len(m.snap.Nodes) - 1
			}
		}
	}
	return m, nil
}

func (m model) View() string {
	var b strings.Builder

	status := "live"
	if m.loading {
		status = "polling..."
	}
	header := fmt.Sprintf("%s  %s",
		titleStyle.Render("noglass fleet"),
		dimStyle.Render(fmt.Sprintf("%s • %d nodes (%d online, %d agent) • refresh %s",
			status, m.snap.Summary.Total, m.snap.Summary.Online, m.snap.Summary.AgentReady, m.interval)),
	)
	b.WriteString(header + "\n\n")

	if m.err != nil {
		b.WriteString(failStyle.Render("error: "+m.err.Error()) + "\n")
	}

	if len(m.snap.Nodes) == 0 {
		if m.loading {
			b.WriteString(dimStyle.Render("Discovering Tailscale peers...") + "\n")
		} else {
			b.WriteString(dimStyle.Render("No matching Tailscale macOS peers found.") + "\n")
		}
	} else {
		// Table header
		b.WriteString(dimStyle.Render(fmt.Sprintf("  %-18s %-15s %-11s %-18s %-14s %-12s",
			"NODE", "TAILSCALE IP", "STATE", "BATTERY / UPS", "LOAD / RAM", "DOCTOR")) + "\n")
		b.WriteString(dimStyle.Render(strings.Repeat("─", 94)) + "\n")

		for i, n := range m.snap.Nodes {
			line := formatNodeRow(n)
			if i == m.cursor {
				b.WriteString(selStyle.Render("▸ "+line) + "\n")
			} else {
				b.WriteString("  " + line + "\n")
			}
		}

		// Selected node detail pane
		if m.cursor >= 0 && m.cursor < len(m.snap.Nodes) {
			b.WriteString("\n" + renderDetailPane(m.snap.Nodes[m.cursor]) + "\n")
		}
	}

	b.WriteString("\n" + dimStyle.Render("↑/↓ select  •  r refresh  •  q quit"))
	return b.String()
}

func formatNodeRow(n fleet.NodeState) string {
	name := truncate(n.Peer.HostName, 18)
	ip := truncate(n.Peer.IPv4, 15)

	stateStr := dimStyle.Render(fmt.Sprintf("%-11s", "offline"))
	if n.AgentReachable {
		stateStr = passStyle.Render(fmt.Sprintf("%-11s", fmt.Sprintf("agent %dms", n.LatencyMs)))
	} else if n.Peer.Online {
		stateStr = warnStyle.Render(fmt.Sprintf("%-11s", "ts-only"))
	}

	battStr := fmt.Sprintf("%-18s", "—")
	loadStr := fmt.Sprintf("%-14s", "—")
	docStr := fmt.Sprintf("%-12s", "—")

	if n.AgentReachable && n.Snapshot != nil {
		st := n.Snapshot
		if st.Battery.Present {
			lim := "no-cap"
			if st.Battery.ChargeLimitPct > 0 {
				lim = fmt.Sprintf("cap %d%%", st.Battery.ChargeLimitPct)
			}
			battStr = fmt.Sprintf("%-18s", fmt.Sprintf("%d%% (%s)", st.Battery.Percent, lim))
		} else {
			battStr = fmt.Sprintf("%-18s", "desktop (AC)")
		}
		loadPart := strings.Fields(st.Host.LoadAvg)
		load1 := "?"
		if len(loadPart) > 0 {
			load1 = loadPart[0]
		}
		loadStr = fmt.Sprintf("%-14s", fmt.Sprintf("%s / %.0fG", load1, st.Host.MemoryGB))
	}

	if n.Doctor != nil {
		raw := fmt.Sprintf("%dP %dW %dF", n.Doctor.Passed, n.Doctor.Warned, n.Doctor.Failed)
		switch {
		case n.Doctor.Failed > 0:
			docStr = failStyle.Render(fmt.Sprintf("%-12s", raw))
		case n.Doctor.Warned > 0:
			docStr = warnStyle.Render(fmt.Sprintf("%-12s", raw))
		default:
			docStr = passStyle.Render(fmt.Sprintf("%-12s", raw))
		}
	}

	return fmt.Sprintf("%-18s %-15s %s %s %s %s", name, ip, stateStr, battStr, loadStr, docStr)
}

func renderDetailPane(n fleet.NodeState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s)\n", titleStyle.Render(n.Peer.HostName), n.Peer.DNSName)
	if !n.AgentReachable {
		fmt.Fprintf(&b, "Status : %s\n", n.AgentError)
		fmt.Fprintf(&b, "Hint   : run `noglass bootstrap <user>@%s -f profiles/base-slabtop.yaml` or `sudo noglass agent install`\n", n.Peer.IPv4)
		return boxStyle.Render(strings.TrimRight(b.String(), "\n"))
	}

	st := n.Snapshot
	fmt.Fprintf(&b, "HW     : %s | %s (%d cores, %.0f GB RAM) | macOS %s [%s]\n",
		st.Host.Model, st.Host.CPU, st.Host.CPUCores, st.Host.MemoryGB, st.Host.MacOSVersion, st.Host.Arch)
	fmt.Fprintf(&b, "Power  : sleep=%d autorestart=%d SleepDisabled=%v caffeinate=%v | UPS=%s\n",
		st.Power.AC["sleep"], st.Power.AC["autorestart"], st.Power.SleepDisabled, st.Power.CaffeinateRunning, st.UPS.Mode)
	if st.Battery.Present {
		fmt.Fprintf(&b, "Battery: %d%% (%s) | health %.1f%% (%d cycles) | %.1f°C | %.1fW | limit %d%%\n",
			st.Battery.Percent, st.Battery.PowerSource, st.Battery.HealthPercent, st.Battery.CycleCount,
			st.Battery.TempCelsius, st.Battery.PowerWatts, st.Battery.ChargeLimitPct)
	}
	fmt.Fprintf(&b, "Disk   : free %s | SMART=%s\n", st.Host.Disk.RootFreeGB, st.Host.Disk.SMARTStatus)

	if n.Doctor != nil {
		for _, c := range n.Doctor.Checks {
			if c.Status == doctor.Pass {
				continue
			}
			tag := warnStyle.Render("[WARN]")
			if c.Status == doctor.Fail {
				tag = failStyle.Render("[FAIL]")
			}
			fmt.Fprintf(&b, "%s %s\n", tag, c.Summary)
		}
	}
	return boxStyle.Render(strings.TrimRight(b.String(), "\n"))
}

func truncate(s string, max int) string {
	s = sanitizeTerm(s)
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

// sanitizeTerm strips ANSI escape sequences and control characters from untrusted remote node strings.
func sanitizeTerm(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inEsc := false
	for _, r := range s {
		if inEsc {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '\a' {
				inEsc = false
			}
			continue
		}
		if r == '\x1b' {
			inEsc = true
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
