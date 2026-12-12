package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
	"github.com/vaclavik-xyz/noglass/internal/doctor"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
)

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("86"))
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	passStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	warnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	failStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true)
	selStyle   = lipgloss.NewStyle().Background(lipgloss.Color("236"))
	labelStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Width(9)
	boxStyle   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("238")).Padding(0, 1)
	keyStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("86")).Bold(true)
)

type pollMsg struct {
	snap fleet.Snapshot
	err  error
}

type tickMsg time.Time

type sshDoneMsg struct{ err error }

// Options tunes the interactive fleet monitor.
type Options struct {
	Interval    time.Duration // auto-refresh period
	PollTimeout time.Duration // upper bound for one poll of all nodes
}

type model struct {
	mgr      *fleet.Manager
	opts     Options
	snap     fleet.Snapshot
	err      error
	cursor   int
	loading  bool
	lastPoll time.Time
	flash    string
	width    int
	height   int
}

// Run launches the interactive Bubble Tea fleet monitor.
func Run(mgr *fleet.Manager, opts Options) error {
	if opts.Interval <= 0 {
		opts.Interval = 10 * time.Second
	}
	if opts.PollTimeout <= 0 {
		opts.PollTimeout = 5 * time.Second
	}
	m := model{mgr: mgr, opts: opts, loading: true}
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.doPoll(), m.scheduleTick())
}

func (m model) doPoll() tea.Cmd {
	timeout := m.opts.PollTimeout
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		snap, err := m.mgr.Poll(ctx)
		return pollMsg{snap: snap, err: err}
	}
}

func (m model) scheduleTick() tea.Cmd {
	return tea.Tick(m.opts.Interval, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) selected() (fleet.NodeState, bool) {
	if m.cursor >= 0 && m.cursor < len(m.snap.Nodes) {
		return m.snap.Nodes[m.cursor], true
	}
	return fleet.NodeState{}, false
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyMsg:
		m.flash = ""
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.snap.Nodes)-1 {
				m.cursor++
			}
		case "home", "g":
			m.cursor = 0
		case "end", "G":
			m.cursor = max(0, len(m.snap.Nodes)-1)
		case "r":
			if !m.loading {
				m.loading = true
				return m, m.doPoll()
			}
		case "s", "enter":
			n, ok := m.selected()
			if !ok {
				break
			}
			if n.Peer.Self {
				m.flash = "this is the local machine"
				break
			}
			if !n.Peer.Online {
				m.flash = n.Name + " is offline"
				break
			}
			// Hand the terminal to an interactive ssh session; the view
			// resumes (and refreshes) when it exits.
			c := exec.Command("ssh", sshTarget(n))
			return m, tea.ExecProcess(c, func(err error) tea.Msg { return sshDoneMsg{err} })
		}
	case sshDoneMsg:
		if msg.err != nil {
			m.flash = "ssh: " + msg.err.Error()
		}
		if !m.loading {
			m.loading = true
			return m, m.doPoll()
		}
	case tickMsg:
		cmds := []tea.Cmd{m.scheduleTick()}
		if !m.loading { // never stack polls when one is slower than the interval
			m.loading = true
			cmds = append(cmds, m.doPoll())
		}
		return m, tea.Batch(cmds...)
	case pollMsg:
		m.loading = false
		m.err = msg.err
		if msg.err == nil {
			m.snap = msg.snap
			m.lastPoll = time.Now()
			if m.cursor >= len(m.snap.Nodes) {
				m.cursor = max(0, len(m.snap.Nodes)-1)
			}
		}
	}
	return m, nil
}

func sshTarget(n fleet.NodeState) string {
	if n.Role != "" || n.Peer.DNSName == "" { // inventory node: name is the ssh alias
		return n.Name
	}
	return n.Peer.DNSName
}

func (m model) View() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n\n")

	if m.err != nil {
		b.WriteString(failStyle.Render("error: "+m.err.Error()) + "\n\n")
	}

	if len(m.snap.Nodes) == 0 {
		if m.loading {
			b.WriteString(dimStyle.Render("Probing fleet…") + "\n")
		} else {
			b.WriteString(dimStyle.Render("No nodes found.") + "\n")
		}
	} else {
		b.WriteString(dimStyle.Render(fmt.Sprintf("    %-16s %-8s %-*s %-11s %-*s %-10s %-5s %-9s %s",
			"NODE", "ROLE", deviceW, "DEVICE", "LINK", powerW, "POWER", "BATT AGE", "LOAD", "DOCTOR", "DRIFT")) + "\n")
		for i, n := range m.snap.Nodes {
			row := formatNodeRow(n)
			if i == m.cursor {
				b.WriteString(selStyle.Render(keyStyle.Render("▸ ")+row) + "\n")
			} else {
				b.WriteString("  " + row + "\n")
			}
		}
		if n, ok := m.selected(); ok {
			b.WriteString("\n" + renderDetailPane(n, m.width) + "\n")
		}
	}

	footer := fmt.Sprintf("%s select  %s ssh  %s refresh  %s quit",
		keyStyle.Render("↑↓"), keyStyle.Render("s/⏎"), keyStyle.Render("r"), keyStyle.Render("q"))
	if m.flash != "" {
		footer = warnStyle.Render(m.flash) + "   " + footer
	}
	b.WriteString("\n" + dimStyle.Render(footer))
	return b.String()
}

func (m model) header() string {
	s := m.snap.Summary
	reach, headless, doctorFail, drift := 0, 0, 0, 0
	for _, n := range m.snap.Nodes {
		if n.AgentReachable || n.Via == "ssh" {
			reach++
		}
		if n.Headless {
			headless++
		}
		if n.Doctor != nil && n.Doctor.Failed > 0 {
			doctorFail++
		}
		if len(n.Extra) > 0 {
			drift++
		}
	}
	parts := []string{fmt.Sprintf("%d nodes", s.Total), fmt.Sprintf("%d reachable", reach)}
	if headless > 0 {
		parts = append(parts, fmt.Sprintf("%d headless", headless))
	}
	if s.OnBattery > 0 {
		parts = append(parts, warnStyle.Render(fmt.Sprintf("%d on battery", s.OnBattery)))
	}
	if doctorFail > 0 {
		parts = append(parts, failStyle.Render(fmt.Sprintf("%d failing doctor", doctorFail)))
	}
	if drift > 0 {
		parts = append(parts, warnStyle.Render(fmt.Sprintf("%d with drift", drift)))
	}
	state := ""
	if !m.lastPoll.IsZero() {
		state = "updated " + m.lastPoll.Format("15:04:05")
	}
	if m.loading {
		state = strings.TrimSpace("↻ " + state)
	}
	return titleStyle.Render("noglass fleet") + "  " +
		dimStyle.Render(strings.Join(parts, " · ")) + "  " + dimStyle.Render(state)
}

// health is the one-glance status dot for a node.
func health(n fleet.NodeState) string {
	switch {
	case !n.Peer.Online:
		return dimStyle.Render("○")
	case !n.AgentReachable && n.Via == "":
		return failStyle.Render("●")
	case n.Doctor != nil && n.Doctor.Failed > 0:
		return failStyle.Render("●")
	case (n.Doctor != nil && n.Doctor.Warned > 0) || len(n.Extra) > 0:
		return warnStyle.Render("●")
	default:
		return passStyle.Render("●")
	}
}

// fmtLatency shows a probe's round-trip; ssh probes include the remote
// checks, so they are seconds rather than milliseconds.
func fmtLatency(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

func pad(s string, w int) string { return fmt.Sprintf("%-*s", w, truncate(s, w)) }

// powerW fits the longest POWER cell, e.g. "AC 100% held 80% macOS";
// deviceW fits the default hardware label, e.g. `MBP 16" M3 Max 128/8T`.
const (
	powerW  = 22
	deviceW = 22
)

func formatNodeRow(n fleet.NodeState) string {
	name := pad(n.Name, 16)
	role := dimStyle.Render(pad(n.Role, 8))

	var link string
	switch {
	case !n.Peer.Online:
		link = dimStyle.Render(pad("offline", 11))
	case n.Peer.Self:
		link = passStyle.Render(pad("local", 11))
	case n.Via != "":
		link = passStyle.Render(pad(n.Via+" "+fmtLatency(n.LatencyMs), 11))
	default:
		link = failStyle.Render(pad("unreachable", 11))
	}

	power, age, load, doc := pad("—", powerW), pad("—", 10), pad("—", 5), pad("—", 9)
	device := dimStyle.Render(pad("—", deviceW))
	if n.HardwareLabel != "" {
		device = pad(n.HardwareLabel, deviceW)
	}
	if st := n.Snapshot; st != nil {
		if tr := st.BatteryTrend; tr != nil && st.Battery.Present {
			if tr.HealthPer30d != nil {
				age = pad(tr.Short(), 10)
			} else {
				age = dimStyle.Render(pad(tr.Short(), 10))
			}
		}
		switch {
		case !st.Battery.Present:
			power = pad("desktop", powerW)
		case st.Battery.PowerSource == "Battery Power":
			power = warnStyle.Render(pad(fmt.Sprintf("BATTERY %d%%", st.Battery.Percent), powerW))
		default:
			lim := st.Battery.EffectiveLimit()
			txt := pad(fmt.Sprintf("AC %d%% %s", st.Battery.Percent, lim.Short()), powerW)
			// Only a noglass cap is under our control; anything else is
			// worth a look on a 24/7 node (doctor WARN/FAIL).
			if lim.Source != battery.SourceNoglass && n.Headless {
				power = warnStyle.Render(txt)
			} else {
				power = txt
			}
		}
		load1 := "?"
		if f := strings.Fields(st.Host.LoadAvg); len(f) > 0 {
			load1 = f[0]
		}
		load = pad(load1, 5)
	} else if n.NoNoglass && n.Via != "" {
		power = dimStyle.Render(pad("no noglass", powerW))
	} else if n.StatusErr {
		power = failStyle.Render(pad("status failed", powerW))
	}
	if d := n.Doctor; d != nil {
		switch {
		case d.Failed > 0:
			doc = failStyle.Render(pad(fmt.Sprintf("%dF %dW", d.Failed, d.Warned), 9))
		case d.Warned > 0:
			doc = warnStyle.Render(pad(fmt.Sprintf("%dW", d.Warned), 9))
		default:
			doc = passStyle.Render(pad("ok", 9))
		}
	}
	drift := dimStyle.Render("—")
	if n.ExtraChecked {
		if len(n.Extra) > 0 {
			drift = warnStyle.Render(fmt.Sprintf("%d", len(n.Extra)))
		} else {
			drift = passStyle.Render("ok")
		}
	}
	return fmt.Sprintf("%s %s %s %s %s %s %s %s %s %s", health(n), name, role, device, link, power, age, load, doc, drift)
}

// detailWidth is the room for a value inside the detail box (box border,
// padding and the label column); long remote lines are cut, not wrapped.
var detailWidth = 0

func line(b *strings.Builder, label, value string) {
	if detailWidth > 10 && !strings.Contains(value, "\x1b") && lipgloss.Width(value) > detailWidth {
		value = truncate(value, detailWidth)
	}
	b.WriteString(labelStyle.Render(label) + value + "\n")
}

func renderDetailPane(n fleet.NodeState, width int) string {
	detailWidth = width - 4 - 9
	var b strings.Builder
	title := titleStyle.Render(n.Name)
	if n.Role != "" {
		title += dimStyle.Render("  " + n.Role)
	}
	if n.Headless {
		title += dimStyle.Render(" · headless")
	}
	if n.Peer.IPv4 != "" {
		title += dimStyle.Render(" · " + n.Peer.IPv4)
	}
	b.WriteString(title + "\n")

	switch {
	case !n.Peer.Online:
		line(&b, "status", dimStyle.Render("offline in Tailscale"))
	case n.Via == "" && !n.AgentReachable:
		line(&b, "status", failStyle.Render(n.AgentError))
	}

	if st := n.Snapshot; st != nil {
		if hw := st.Host.HardwareSummary(); hw != "" {
			line(&b, "hardware", hw)
		} else {
			line(&b, "hardware", fmt.Sprintf("%s · %s (%d cores, %.0f GB)", st.Host.Model, st.Host.CPU, st.Host.CPUCores, st.Host.MemoryGB))
		}
		if id := st.Host.HardwareIdentity(); id != "" {
			line(&b, "identity", id)
		}
		os := "macOS " + st.Host.MacOSVersion
		if st.Host.Uptime != "" {
			os += dimStyle.Render(" · up " + st.Host.Uptime)
		}
		line(&b, "system", os)
		line(&b, "power", fmt.Sprintf("sleep=%d autorestart=%d SleepDisabled=%v caffeinate=%v",
			st.Power.AC["sleep"], st.Power.AC["autorestart"], st.Power.SleepDisabled, st.Power.CaffeinateRunning))
		if st.Battery.Present {
			line(&b, "battery", fmt.Sprintf("%d%% %s · health %.0f%% · %d cycles · %.0f°C",
				st.Battery.Percent, st.Battery.PowerSource, st.Battery.HealthPercent, st.Battery.CycleCount, st.Battery.TempCelsius))
			if tr := st.BatteryTrend; tr != nil {
				line(&b, "batt age", trendDetail(*tr))
			}
		}
		disk := "free " + st.Host.Disk.RootFreeGB
		if st.Host.Disk.SMARTStatus != "" {
			disk += " · SMART " + st.Host.Disk.SMARTStatus
		}
		line(&b, "disk", disk)
	}

	if d := n.Doctor; d != nil {
		for _, c := range d.Checks {
			if c.Status == doctor.Pass {
				continue
			}
			tag := warnStyle.Render("WARN")
			if c.Status == doctor.Fail {
				tag = failStyle.Render("FAIL")
			}
			line(&b, "doctor", tag+" "+truncate(c.Summary, max(10, detailWidth-5)))
			if c.Fix != "" {
				line(&b, "", dimStyle.Render("→ "+truncate(c.Fix, max(10, detailWidth-2))))
			}
		}
	}
	for _, e := range n.Extra {
		line(&b, "drift", sanitizeTerm(e))
	}

	style := boxStyle
	if width > 4 {
		style = style.Width(width - 2)
	}
	return style.Render(strings.TrimRight(b.String(), "\n"))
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

// trendDetail spells out the battery ageing trend for the node detail pane.
func trendDetail(t history.Trend) string {
	parts := []string{}
	for _, w := range t.Windows {
		if w.OK {
			parts = append(parts, fmt.Sprintf("%dd %+.1f%% (%+d mAh)", w.Days, w.HealthDelta, w.CapacityDeltaMah))
		} else {
			parts = append(parts, fmt.Sprintf("%dd n/a", w.Days))
		}
	}
	if t.CyclesPerDay != nil {
		parts = append(parts, fmt.Sprintf("%.2f cycles/day", *t.CyclesPerDay))
	}
	return fmt.Sprintf("%s · %s (%d records)", t.Short(), strings.Join(parts, " · "), t.Records)
}
