package fleet

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

func TestParseInventory(t *testing.T) {
	in := "# comment\n" +
		"merkur\t100.1.1.1\tadmin\tmacos\tserver\ttrue\ttrue\n" +
		"\n" +
		"jupiter\t100.1.1.2\tadmin\tmacos\tdev\ttrue\n" + // no headless column
		"macbench\t100.1.1.3\tfilip\tmacos\t-\tfalse\n" // unmanaged: dropped
	nodes, err := ParseInventory(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("want 2 managed nodes, got %d: %+v", len(nodes), nodes)
	}
	if n := nodes[0]; n.Name != "merkur" || n.Role != "server" || !n.Headless || n.IP != "100.1.1.1" {
		t.Fatalf("bad merkur: %+v", n)
	}
	if nodes[1].Headless {
		t.Fatalf("missing headless column must mean false")
	}
	if _, err := ParseInventory(strings.NewReader("broken\tline\n")); err == nil {
		t.Fatalf("short line must be an error")
	}
}

const statusJSON = `{"host":{"hostname":"Merkur","cpu":"Apple M1","memory_gb":8,"macos_version":"26.5.2"},"battery":{"present":true,"percent":80}}`
const doctorJSON = `{"hostname":"Merkur","checks":[{"id":"power.autorestart","status":"FAIL","summary":"off"}],"passed":4,"warned":0,"failed":1}`

func TestParseSSHProbe(t *testing.T) {
	out := markStatus + "\n" + statusJSON + "\n" + markDoctor + "\n" + doctorJSON + "\n" +
		markExtra + "\n✗ chybí [brew]: batt\n\n✗ updaty: 3\n" + markEnd + "\n"
	res, err := parseSSHProbe(out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Snapshot == nil || res.Snapshot.Host.CPU != "Apple M1" || res.Snapshot.Battery.Percent != 80 {
		t.Fatalf("status not parsed: %+v", res.Snapshot)
	}
	if res.Doctor == nil || res.Doctor.Failed != 1 {
		t.Fatalf("doctor not parsed: %+v", res.Doctor)
	}
	if len(res.Extra) != 2 || res.Extra[0] != "✗ chybí [brew]: batt" {
		t.Fatalf("extra lines wrong: %q", res.Extra)
	}
}

func TestParseSSHProbeWithoutNoglassOrEnd(t *testing.T) {
	res, err := parseSSHProbe(markStatus + "\n" + markExtra + "\nfine\n" + markEnd + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !res.NoNoglass || res.Snapshot != nil || len(res.Extra) != 1 {
		t.Fatalf("node without noglass: %+v", res)
	}
	if _, err := parseSSHProbe(markStatus + "\n" + statusJSON + "\n"); err == nil {
		t.Fatalf("a probe cut off before the end marker must be an error")
	}
}

// stubRunner answers ssh with canned output and has no tailscale binary.
type stubRunner struct {
	*execx.OSRunner
	mu      sync.Mutex
	scripts map[string]string // ssh target -> script it received
	fail    map[string]bool
}

func (s *stubRunner) LookPath(string) (string, error) { return "", errors.New("not found") }

func (s *stubRunner) Stat(string) (fs.FileInfo, error) { return nil, errors.New("not found") }

func (s *stubRunner) Run(_ context.Context, name string, args ...string) (execx.CmdResult, error) {
	if name != "ssh" {
		return execx.CmdResult{ExitCode: 1}, errors.New("unexpected command " + name)
	}
	target, script := args[len(args)-2], args[len(args)-1]
	s.mu.Lock()
	s.scripts[target] = script
	s.mu.Unlock()
	if s.fail[target] {
		return execx.CmdResult{ExitCode: 255, Stderr: "ssh: connect to host x port 22: Connection refused\n"}, errors.New("exit status 255")
	}
	out := markStatus + "\n" + statusJSON + "\n"
	if strings.Contains(script, markDoctor) {
		out += markDoctor + "\n" + doctorJSON + "\n"
	}
	if strings.Contains(script, markExtra) {
		out += markExtra + "\n✗ drift\n"
	}
	// Non-zero exit (drift check found something) must not discard the data.
	return execx.CmdResult{Stdout: out + markEnd + "\n", ExitCode: 1}, errors.New("exit status 1")
}

func TestPollInventoryOverSSH(t *testing.T) {
	r := &stubRunner{OSRunner: execx.NewOSRunner(true), scripts: map[string]string{}, fail: map[string]bool{"gone": true}}
	mgr := NewManager(Options{
		WithDoctor: true,
		Transport:  "ssh",
		SSHExtra:   "fleet check",
		Inventory: []InventoryNode{
			{Name: "merkur", IP: "100.1.1.1", Role: "server", Managed: true, Headless: true},
			{Name: "jupiter", IP: "100.1.1.2", Role: "dev", Managed: true},
			{Name: "gone", IP: "100.1.1.3", Role: "dev", Managed: true},
		},
	}, r)
	snap, err := mgr.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Nodes) != 3 {
		t.Fatalf("want 3 nodes, got %d", len(snap.Nodes))
	}
	byName := map[string]NodeState{}
	for _, n := range snap.Nodes {
		byName[n.Name] = n
	}

	m := byName["merkur"]
	if m.Via != "ssh" || m.Snapshot == nil || m.Doctor == nil || len(m.Extra) != 1 || !m.Headless {
		t.Fatalf("headless node over ssh: %+v", m)
	}
	j := byName["jupiter"]
	if j.Via != "ssh" || j.Doctor != nil {
		t.Fatalf("doctor must only run on headless nodes: %+v", j)
	}
	if strings.Contains(r.scripts["jupiter"], markDoctor) {
		t.Fatalf("non-headless probe script asked for doctor")
	}
	g := byName["gone"]
	if g.Via != "" || !strings.Contains(g.AgentError, "Connection refused") {
		t.Fatalf("unreachable node must surface the ssh error: %+v", g)
	}
	if snap.Summary.FailingChecks != 1 {
		t.Fatalf("summary should count doctor fails from ssh nodes, got %d", snap.Summary.FailingChecks)
	}
}

func TestAgentTransportNeverUsesSSH(t *testing.T) {
	r := &stubRunner{OSRunner: execx.NewOSRunner(true), scripts: map[string]string{}}
	mgr := NewManager(Options{
		Transport: "agent",
		AgentPort: 1, // nothing listens: agent probe fails fast
		Inventory: []InventoryNode{{Name: "merkur", IP: "127.0.0.1", Managed: true}},
	}, r)
	snap, err := mgr.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 0 {
		t.Fatalf("agent transport ran ssh: %v", r.scripts)
	}
	if snap.Nodes[0].Via != "" {
		t.Fatalf("no transport answered, Via must stay empty: %+v", snap.Nodes[0])
	}
}
