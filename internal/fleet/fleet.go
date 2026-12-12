package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/display"
	"github.com/vaclavik-xyz/noglass/internal/doctor"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
)

// Options configures Tailscale peer discovery and agent HTTP polling.
type Options struct {
	AgentPort     int
	Token         string
	Tag           string
	Names         []string
	AllOS         bool
	Timeout       time.Duration
	ActionTimeout time.Duration
	WithDoctor    bool

	// Inventory, when set, replaces Tailscale discovery: exactly these
	// machines are shown, addressed by their ssh alias.
	Inventory []InventoryNode
	// Transport: "agent" (HTTP agent only), "ssh" (ssh only) or "auto"
	// (agent first, ssh when no agent answers). Empty means "agent", or
	// "auto" when an inventory is given.
	Transport string
	// SSHExtra is an optional shell command run on each node over ssh; its
	// output lines are shown with the node (e.g. a dotfiles drift check).
	SSHExtra string
	// HardwareFormat is the template for NodeState.HardwareLabel (see
	// sysinfo.HardwareTokens); empty means sysinfo.DefaultHardwareFormat.
	HardwareFormat string
}

// NodeState combines Tailscale peer discovery with live noglass agent telemetry.
type NodeState struct {
	Name      string   `json:"name"`
	Role      string   `json:"role,omitempty"`
	Headless  bool     `json:"headless,omitempty"`
	Via       string   `json:"via,omitempty"` // "agent" or "ssh"
	NoNoglass bool     `json:"no_noglass,omitempty"`
	Extra     []string `json:"extra,omitempty"`
	// ExtraChecked is true when the SSHExtra command actually ran, so an
	// empty Extra means "no drift" rather than "not checked".
	ExtraChecked   bool                `json:"extra_checked,omitempty"`
	StatusErr      bool                `json:"status_error,omitempty"` // noglass present, status failed
	Peer           tailscale.Peer      `json:"peer"`
	AgentURL       string              `json:"agent_url,omitempty"`
	AgentReachable bool                `json:"agent_reachable"`
	AgentError     string              `json:"agent_error,omitempty"`
	LatencyMs      int64               `json:"latency_ms,omitempty"`
	Snapshot       *agent.NodeSnapshot `json:"snapshot,omitempty"`
	Doctor         *doctor.Report      `json:"doctor,omitempty"`
	// HardwareLabel is the short device description rendered from
	// Options.HardwareFormat, e.g. `MBP 14" M4 16/512`. The TUI, the fleet
	// table and the serve dashboard all show this one value.
	HardwareLabel string `json:"hardware_label,omitempty"`
}

// Summary aggregates fleet-wide health counters.
type Summary struct {
	Total         int `json:"total"`
	Online        int `json:"online"`
	AgentReady    int `json:"agent_ready"`
	OnBattery     int `json:"on_battery"`
	FailingChecks int `json:"failing_checks"`
	WarnChecks    int `json:"warn_checks"`
}

// Snapshot is the complete state of all discovered nodes at a point in time.
type Snapshot struct {
	Timestamp time.Time   `json:"timestamp"`
	Summary   Summary     `json:"summary"`
	Nodes     []NodeState `json:"nodes"`
}

// Manager discovers peers on Tailscale and talks to their noglass agents.
type Manager struct {
	opts         Options
	runner       execx.Runner
	probeClient  *http.Client
	actionClient *http.Client
}

// NewManager creates a fleet Manager.
func NewManager(opts Options, r execx.Runner) *Manager {
	if opts.AgentPort <= 0 {
		opts.AgentPort = agent.DefaultPort
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 2500 * time.Millisecond
	}
	if opts.ActionTimeout <= 0 {
		opts.ActionTimeout = 30 * time.Second
	}
	if opts.Transport == "" {
		opts.Transport = "agent"
		if len(opts.Inventory) > 0 {
			opts.Transport = "auto"
		}
	}
	return &Manager{
		opts:         opts,
		runner:       r,
		probeClient:  &http.Client{Timeout: opts.Timeout},
		actionClient: &http.Client{Timeout: opts.ActionTimeout},
	}
}

func (m *Manager) baseURL(ip string) string {
	return "http://" + net.JoinHostPort(ip, strconv.Itoa(m.opts.AgentPort))
}

// Poll discovers Tailscale peers and concurrently fetches live status (and optional doctor) from agents.
func (m *Manager) Poll(ctx context.Context) (Snapshot, error) {
	targets, err := m.targets(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	nodes := make([]NodeState, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(idx int, t target) {
			defer wg.Done()
			nodes[idx] = m.probe(ctx, t)
		}(i, t)
	}
	wg.Wait()

	snap := Snapshot{
		Timestamp: time.Now().UTC(),
		Nodes:     nodes,
	}
	for _, n := range nodes {
		snap.Summary.Total++
		if n.Peer.Online {
			snap.Summary.Online++
		}
		if n.AgentReachable || n.Via == "ssh" {
			if n.AgentReachable {
				snap.Summary.AgentReady++
			}
			if n.Snapshot != nil && n.Snapshot.Battery.Present && n.Snapshot.Battery.PowerSource == "Battery Power" {
				snap.Summary.OnBattery++
			}
			if n.Doctor != nil {
				snap.Summary.FailingChecks += n.Doctor.Failed
				snap.Summary.WarnChecks += n.Doctor.Warned
			}
		}
	}
	return snap, nil
}

// target is one node to probe: a Tailscale peer plus optional inventory data.
type target struct {
	peer tailscale.Peer
	inv  *InventoryNode
}

func (m *Manager) targets(ctx context.Context) ([]target, error) {
	if len(m.opts.Inventory) == 0 {
		peers, err := tailscale.DiscoverPeers(ctx, m.runner, tailscale.DiscoverOptions{
			OnlyMacOS: !m.opts.AllOS,
			Tag:       m.opts.Tag,
			Names:     m.opts.Names,
		})
		if err != nil {
			return nil, err
		}
		out := make([]target, len(peers))
		for i, p := range peers {
			out[i] = target{peer: p}
		}
		return out, nil
	}

	// Inventory mode: Tailscale only tells us who is online and which node
	// is this machine. Without Tailscale every node is simply tried.
	byIP := map[string]tailscale.Peer{}
	peers, tsErr := tailscale.DiscoverPeers(ctx, m.runner, tailscale.DiscoverOptions{})
	if tsErr == nil {
		for _, p := range peers {
			for _, ip := range p.TailscaleIPs {
				byIP[ip] = p
			}
		}
	}
	var out []target
	for i := range m.opts.Inventory {
		inv := m.opts.Inventory[i]
		if len(m.opts.Names) > 0 && !containsFold(m.opts.Names, inv.Name) {
			continue
		}
		p, ok := byIP[inv.IP]
		if !ok {
			p = tailscale.Peer{IPv4: inv.IP, TailscaleIPs: []string{inv.IP}, Online: tsErr != nil}
		}
		p.HostName = inv.Name
		if p.IPv4 == "" {
			p.IPv4 = inv.IP
		}
		out = append(out, target{peer: p, inv: &inv})
	}
	return out, nil
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), s) {
			return true
		}
	}
	return false
}

func (m *Manager) probe(ctx context.Context, t target) NodeState {
	ns := m.probeNode(ctx, t)
	if ns.Snapshot != nil {
		ns.HardwareLabel = ns.Snapshot.Host.HardwareLabel(m.opts.HardwareFormat)
	}
	return ns
}

func (m *Manager) probeNode(ctx context.Context, t target) NodeState {
	var ns NodeState
	if m.opts.Transport != "ssh" {
		ns = m.probePeer(ctx, t.peer)
	} else {
		ns = NodeState{Peer: t.peer}
		if !t.peer.Online {
			ns.AgentError = "peer offline"
		}
	}
	ns.Name = t.peer.HostName
	withDoctor := m.opts.WithDoctor
	if t.inv != nil {
		ns.Name, ns.Role, ns.Headless = t.inv.Name, t.inv.Role, t.inv.Headless
		// Survivability checks only mean something on headless nodes.
		withDoctor = withDoctor && t.inv.Headless
	}
	if ns.AgentReachable {
		ns.Via = "agent"
		if t.inv != nil && !t.inv.Headless {
			ns.Doctor = nil // same rule as the ssh path
		}
		// The agent has no drift check; run the extra command over ssh so
		// agent nodes are not shown as drift-free without being checked.
		if m.opts.SSHExtra != "" && m.opts.Transport != "agent" {
			if res, _, err := m.probeSSH(ctx, m.sshTarget(t), t.peer.Self, false); err == nil {
				ns.Extra, ns.ExtraChecked = res.Extra, true
			}
		}
		return ns
	}
	if m.opts.Transport == "agent" || !t.peer.Online {
		return ns
	}
	res, lat, err := m.probeSSH(ctx, m.sshTarget(t), t.peer.Self, withDoctor)
	if err != nil {
		ns.AgentError = conciseErr(err)
		return ns
	}
	ns.Via = "ssh"
	ns.AgentError = ""
	ns.LatencyMs = lat.Milliseconds()
	ns.Snapshot, ns.Doctor, ns.Extra, ns.NoNoglass, ns.StatusErr = res.Snapshot, res.Doctor, res.Extra, res.NoNoglass, res.StatusErr
	ns.ExtraChecked = m.opts.SSHExtra != ""
	return ns
}

// sshTarget is how a node is reached over ssh: its inventory name (an ssh
// alias), else its MagicDNS name.
func (m *Manager) sshTarget(t target) string {
	if t.inv == nil && t.peer.DNSName != "" {
		return t.peer.DNSName
	}
	return t.peer.HostName
}

func (m *Manager) probePeer(ctx context.Context, p tailscale.Peer) NodeState {
	ns := NodeState{Peer: p}
	if !p.Online || p.IPv4 == "" {
		ns.AgentError = "peer offline"
		return ns
	}

	base := m.baseURL(p.IPv4)
	ns.AgentURL = base

	start := time.Now()
	var snap agent.NodeSnapshot
	// Read-only GET probes NEVER send the bearer token (prevents leaking fleet token to unknown/shared peers).
	if err := m.getJSON(ctx, base+"/api/v1/status", &snap); err != nil {
		ns.AgentError = conciseErr(err)
		return ns
	}
	ns.LatencyMs = time.Since(start).Milliseconds()
	ns.AgentReachable = true
	ns.Snapshot = &snap

	if m.opts.WithDoctor {
		var rep doctor.Report
		if err := m.getJSON(ctx, base+"/api/v1/doctor", &rep); err == nil {
			ns.Doctor = &rep
		}
	}
	return ns
}

// DoctorNode fetches a fresh survivability audit from a discovered fleet peer.
func (m *Manager) DoctorNode(ctx context.Context, hostOrIP string) (*doctor.Report, error) {
	ip, err := m.resolveDiscoveredPeerIP(ctx, hostOrIP)
	if err != nil {
		return nil, err
	}
	var rep doctor.Report
	if err := m.getJSON(ctx, m.baseURL(ip)+"/api/v1/doctor", &rep); err != nil {
		return nil, err
	}
	return &rep, nil
}

// SetBatteryLimit updates the SMC charge limit on a discovered fleet peer via its agent API.
func (m *Manager) SetBatteryLimit(ctx context.Context, hostOrIP string, limit int) (string, error) {
	ip, err := m.resolveDiscoveredPeerIP(ctx, hostOrIP)
	if err != nil {
		return "", err
	}
	var resp struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	err = m.postJSON(ctx, m.baseURL(ip)+"/api/v1/actions/battery-limit", map[string]int{"limit": limit}, &resp)
	if err != nil {
		return "", err
	}
	if resp.Error != "" {
		return "", fmt.Errorf("%s", resp.Error)
	}
	return resp.Message, nil
}

// RebootNode triggers a remote reboot on a discovered fleet peer via its agent API.
func (m *Manager) RebootNode(ctx context.Context, hostOrIP string, authRestart bool) (string, error) {
	ip, err := m.resolveDiscoveredPeerIP(ctx, hostOrIP)
	if err != nil {
		return "", err
	}
	var resp struct {
		OK     bool   `json:"ok"`
		Mode   string `json:"mode"`
		DryRun bool   `json:"dry_run"`
	}
	err = m.postJSON(ctx, m.baseURL(ip)+"/api/v1/actions/reboot", map[string]bool{"auth_restart": authRestart}, &resp)
	if err != nil {
		return "", err
	}
	return resp.Mode, nil
}

// SetDisplay toggles an on-demand CGVirtualDisplay on a discovered fleet peer.
func (m *Manager) SetDisplay(ctx context.Context, hostOrIP, action string, spec display.Spec, screenSharing bool) error {
	ip, err := m.resolveDiscoveredPeerIP(ctx, hostOrIP)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"action":         action,
		"width":          spec.Width,
		"height":         spec.Height,
		"refresh_hz":     spec.RefreshHz,
		"hidpi":          spec.HiDPI,
		"screen_sharing": screenSharing,
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := m.postJSON(ctx, m.baseURL(ip)+"/api/v1/actions/display", payload, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

// TartAction executes start/stop/delete on a Tart VM on a discovered fleet peer.
func (m *Manager) TartAction(ctx context.Context, hostOrIP, action, vmName string) error {
	ip, err := m.resolveDiscoveredPeerIP(ctx, hostOrIP)
	if err != nil {
		return err
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := m.postJSON(ctx, m.baseURL(ip)+"/api/v1/actions/tart", map[string]string{
		"action": action,
		"name":   vmName,
	}, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

// resolveDiscoveredPeerIP only allows targeting peers actually present in the filtered Tailscale peer set
// (never arbitrary caller-supplied 100.x IPs, preventing bearer-token exfiltration / SSRF).
func (m *Manager) resolveDiscoveredPeerIP(ctx context.Context, hostOrIP string) (string, error) {
	target := strings.TrimSpace(hostOrIP)
	if target == "" {
		return "", fmt.Errorf("empty target node")
	}
	peers, err := tailscale.DiscoverPeers(ctx, m.runner, tailscale.DiscoverOptions{
		OnlyMacOS: !m.opts.AllOS,
		Tag:       m.opts.Tag,
		Names:     m.opts.Names,
	})
	if err != nil {
		return "", err
	}
	lower := strings.ToLower(target)
	for _, p := range peers {
		shortDNS := strings.ToLower(strings.Split(p.DNSName, ".")[0])
		if strings.ToLower(p.HostName) == lower || shortDNS == lower || strings.ToLower(p.DNSName) == lower || p.IPv4 == target {
			if p.IPv4 == "" {
				return "", fmt.Errorf("peer %s has no Tailscale IPv4", target)
			}
			return p.IPv4, nil
		}
		for _, ip := range p.TailscaleIPs {
			if ip == target {
				return ip, nil
			}
		}
	}
	return "", fmt.Errorf("target %q is not a discovered peer in this fleet", target)
}

func (m *Manager) getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := m.probeClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return parseHTTPError(resp)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (m *Manager) postJSON(ctx context.Context, url string, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.opts.Token != "" {
		req.Header.Set("Authorization", "Bearer "+m.opts.Token)
	}
	resp, err := m.actionClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return parseHTTPError(resp)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func parseHTTPError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var parsed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &parsed) == nil && parsed.Error != "" {
		return fmt.Errorf("%s (HTTP %d)", parsed.Error, resp.StatusCode)
	}
	msg := strings.TrimSpace(string(raw))
	if msg != "" {
		return fmt.Errorf("%s (HTTP %d)", msg, resp.StatusCode)
	}
	return fmt.Errorf("HTTP %d", resp.StatusCode)
}

func conciseErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "connection refused"):
		return "agent not running (port closed)"
	case strings.Contains(s, "deadline exceeded"), strings.Contains(s, "Client.Timeout"):
		return "agent timeout"
	default:
		return s
	}
}
