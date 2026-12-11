package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/doctor"
)

// Section markers in the combined ssh probe output. One ssh round-trip
// collects status, doctor and the optional extra command.
const (
	markStatus = "@@NOGLASS-STATUS@@"
	markDoctor = "@@NOGLASS-DOCTOR@@"
	markExtra  = "@@NOGLASS-EXTRA@@"
	markEnd    = "@@NOGLASS-END@@"
	markNone   = "@@NOGLASS-MISSING@@"
)

// sshProbeScript builds the remote shell script. noglass lives in
// ~/.local/bin (go install) or Homebrew; a node without noglass still
// reports the extra command (e.g. Linux servers).
func sshProbeScript(withDoctor bool, extra string) string {
	var b strings.Builder
	b.WriteString(`export PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; `)
	b.WriteString(`echo ` + markStatus + `; if command -v noglass >/dev/null 2>&1; then noglass status --json 2>/dev/null; else echo ` + markNone + `; fi; `)
	if withDoctor {
		b.WriteString(`echo ` + markDoctor + `; command -v noglass >/dev/null 2>&1 && noglass doctor --json 2>/dev/null; `)
	}
	if strings.TrimSpace(extra) != "" {
		b.WriteString(`echo ` + markExtra + `; ( ` + extra + ` ) 2>&1; `)
	}
	b.WriteString(`echo ` + markEnd)
	return b.String()
}

type sshResult struct {
	Snapshot  *agent.NodeSnapshot
	Doctor    *doctor.Report
	Extra     []string
	NoNoglass bool // noglass is not installed on the node
	StatusErr bool // noglass is installed but its status failed
}

// parseSSHProbe splits the combined output into its sections. It only
// succeeds when the end marker arrived, so a dropped connection is an error
// rather than a silently empty node.
func parseSSHProbe(out string) (sshResult, error) {
	var res sshResult
	if !strings.Contains(out, markEnd) {
		return res, fmt.Errorf("incomplete ssh probe output")
	}
	sections := map[string]*strings.Builder{}
	cur := ""
	for _, line := range strings.Split(out, "\n") {
		switch strings.TrimSpace(line) {
		case markStatus, markDoctor, markExtra:
			cur = strings.TrimSpace(line)
			sections[cur] = &strings.Builder{}
			continue
		case markEnd:
			cur = ""
			continue
		}
		if cur != "" {
			sections[cur].WriteString(line + "\n")
		}
	}

	if s := strings.TrimSpace(text(sections[markStatus])); s == markNone {
		res.NoNoglass = true
	} else if s != "" {
		var snap agent.NodeSnapshot
		if err := json.Unmarshal([]byte(s), &snap); err != nil {
			return res, fmt.Errorf("parse remote noglass status: %w", err)
		}
		snap.Timestamp = time.Now().UTC()
		res.Snapshot = &snap
	} else {
		res.StatusErr = true
	}
	if s := strings.TrimSpace(text(sections[markDoctor])); s != "" {
		var rep doctor.Report
		if err := json.Unmarshal([]byte(s), &rep); err == nil {
			res.Doctor = &rep
		}
	}
	for _, l := range strings.Split(text(sections[markExtra]), "\n") {
		if l = strings.TrimRight(l, " \t"); strings.TrimSpace(l) != "" {
			res.Extra = append(res.Extra, l)
		}
	}
	return res, nil
}

func text(b *strings.Builder) string {
	if b == nil {
		return ""
	}
	return b.String()
}

// probeSSH collects a node's state over ssh (or locally for this machine).
// It needs no agent and no root: only the ssh access the fleet already has.
func (m *Manager) probeSSH(ctx context.Context, target string, local, withDoctor bool) (sshResult, time.Duration, error) {
	script := sshProbeScript(withDoctor, m.opts.SSHExtra)
	start := time.Now()
	var (
		stdout string
		err    error
	)
	if local {
		res, rerr := m.runner.Run(ctx, "/bin/sh", "-c", script)
		stdout, err = res.Stdout, rerr
	} else {
		res, rerr := m.runner.Run(ctx, "ssh",
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=5",
			"-T", target, script)
		stdout, err = res.Stdout, rerr
		if err != nil && res.ExitCode == 255 {
			return sshResult{}, 0, fmt.Errorf("ssh: %s", firstLine(res.Stderr, "connection failed"))
		}
	}
	// The script's own exit status is irrelevant (extra commands such as a
	// drift check exit non-zero on findings); trust the end marker instead.
	res, perr := parseSSHProbe(stdout)
	if perr != nil {
		if err != nil {
			return sshResult{}, 0, err
		}
		return sshResult{}, 0, perr
	}
	return res, time.Since(start), nil
}

func firstLine(s, fallback string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return fallback
}
