package execx

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultCommandTimeout prevents hung macOS utilities (pmset, ioreg, batt)
	// from stalling background watchdogs or HTTP handlers indefinitely.
	DefaultCommandTimeout = 30 * time.Second
	maxRecordedActions    = 200
)

// CmdResult holds the captured output of a command execution.
type CmdResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner abstracts OS command execution and filesystem writes so modules are
// deterministic to unit-test and natively support --dry-run planning.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (CmdResult, error)
	Mutate(ctx context.Context, desc string, name string, args ...string) (CmdResult, error)
	MutateInteractive(ctx context.Context, desc string, name string, args ...string) error
	WriteFile(path string, data []byte, perm fs.FileMode) error
	WriteFileOwned(path string, data []byte, perm fs.FileMode, dirPerm fs.FileMode, uid, gid int) error
	ReadFile(path string) ([]byte, error)
	Stat(path string) (fs.FileInfo, error)
	LookPath(file string) (string, error)
	IsRoot() bool
	DryRun() bool
	Actions() []string
}

// OSRunner executes real commands against the local macOS host.
// All state access is safe for concurrent use across HTTP handlers and watchdogs.
type OSRunner struct {
	dryRun  bool
	mu      sync.Mutex
	actions []string
}

// NewOSRunner returns an OSRunner. When dryRun is true, read-only Run calls
// still execute so inspections work, while Mutate and WriteFile only record
// planned actions.
func NewOSRunner(dryRun bool) *OSRunner {
	return &OSRunner{dryRun: dryRun}
}

func (r *OSRunner) DryRun() bool { return r.dryRun }
func (r *OSRunner) IsRoot() bool { return os.Geteuid() == 0 }

func (r *OSRunner) Actions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.actions...)
}

func (r *OSRunner) recordAction(entry string) {
	redacted := RedactSecrets(entry)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions = append(r.actions, redacted)
	if !r.dryRun && len(r.actions) > maxRecordedActions {
		r.actions = r.actions[len(r.actions)-maxRecordedActions:]
	}
}

func (r *OSRunner) Run(ctx context.Context, name string, args ...string) (CmdResult, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultCommandTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := CmdResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
		}
		return res, err
	}
	return res, nil
}

func (r *OSRunner) Mutate(ctx context.Context, desc string, name string, args ...string) (CmdResult, error) {
	cmdStr := formatCmd(name, args...)
	entry := cmdStr
	if desc != "" {
		entry = fmt.Sprintf("%s: %s", desc, cmdStr)
	}
	r.recordAction(entry)
	if r.dryRun {
		return CmdResult{}, nil
	}
	return r.Run(ctx, name, args...)
}

func (r *OSRunner) MutateInteractive(ctx context.Context, desc string, name string, args ...string) error {
	cmdStr := formatCmd(name, args...)
	entry := cmdStr
	if desc != "" {
		entry = fmt.Sprintf("%s: %s", desc, cmdStr)
	}
	r.recordAction(entry)
	if r.dryRun {
		return nil
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// WriteFile atomically writes data to path and enforces exact permissions (even when overwriting).
func (r *OSRunner) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return r.WriteFileOwned(path, data, perm, 0o755, -1, -1)
}

// WriteFileOwned atomically writes data, enforces perm and parent dirPerm, and optionally chowns both.
func (r *OSRunner) WriteFileOwned(path string, data []byte, perm fs.FileMode, dirPerm fs.FileMode, uid, gid int) error {
	r.recordAction(fmt.Sprintf("write %s (%d bytes, mode %04o)", path, len(data), perm))
	if r.dryRun {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	if dirPerm != 0o755 {
		if err := os.Chmod(dir, dirPerm); err != nil {
			return err
		}
	}
	if uid >= 0 && gid >= 0 && r.IsRoot() {
		if err := os.Chown(dir, uid, gid); err != nil {
			return err
		}
	}

	tmp, err := os.CreateTemp(dir, ".noglass-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if uid >= 0 && gid >= 0 && r.IsRoot() {
		if err := os.Chown(tmpName, uid, gid); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (r *OSRunner) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (r *OSRunner) Stat(path string) (fs.FileInfo, error) {
	return os.Stat(path)
}

func (r *OSRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(--authkey=|--tailscale-authkey[= ]|--token[= ]|--agent-token[= ])([^\s'"]+)`),
	regexp.MustCompile(`(NOGLASS_TS_AUTHKEY=|NOGLASS_AGENT_TOKEN=|TS_AUTHKEY=)(?:'[^']*'|"[^"]*"|[^\s]+)`),
	regexp.MustCompile(`(tskey-[A-Za-z0-9_-]+)`),
}

// RedactSecrets masks Tailscale auth keys and bearer tokens before logging/printing actions.
func RedactSecrets(s string) string {
	out := s
	out = secretPatterns[0].ReplaceAllString(out, "${1}<REDACTED>")
	out = secretPatterns[1].ReplaceAllString(out, "${1}<REDACTED>")
	out = secretPatterns[2].ReplaceAllString(out, "<REDACTED_TSKEY>")
	return out
}

func formatCmd(name string, args ...string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, name)
	for _, a := range args {
		if strings.ContainsAny(a, " \t\n\"'") {
			parts = append(parts, fmt.Sprintf("%q", a))
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}
