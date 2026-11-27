package bootstrap

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/vaclavik-xyz/noglass/internal/agent"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Options configures a remote SSH bootstrap operation from a control Mac to a new slabtop.
type Options struct {
	Target           string // e.g. admin@192.168.1.42
	Port             int
	IdentityFile     string
	ProfilePath      string
	BinaryPath       string // Optional pre-built binary matching remote arch; defaults to current executable
	Hostname         string
	TailscaleAuthKey string
	InstallAgent     bool   // Install & start persistent noglass agent LaunchDaemon
	AgentToken       string // Bearer token written into agent LaunchDaemon (auto-generated if empty & InstallAgent=true)
	SkipDoctor       bool
}

// Result returns steps taken and any auto-generated agent token for the operator to store.
type Result struct {
	Steps               []string
	GeneratedAgentToken string
}

// Run pushes `noglass` + profile over SSH/SCP into a private mktemp directory,
// passes secrets via a mode-0600 file (never remote argv), converges the node,
// installs the authenticated agent LaunchDaemon, and propagates exact exit codes.
func Run(ctx context.Context, r execx.Runner, opts Options) (Result, error) {
	var out Result
	if strings.TrimSpace(opts.Target) == "" {
		return out, fmt.Errorf("target ssh destination is required (e.g. admin@192.168.1.42)")
	}
	if strings.HasPrefix(opts.Target, "-") {
		return out, fmt.Errorf("invalid ssh target %q (cannot start with '-')", opts.Target)
	}
	if opts.ProfilePath == "" {
		return out, fmt.Errorf("profile path is required (-f profiles/base-slabtop.yaml)")
	}
	if _, err := r.Stat(opts.ProfilePath); err != nil {
		return out, fmt.Errorf("profile %s: %w", opts.ProfilePath, err)
	}

	if opts.InstallAgent && opts.AgentToken == "" {
		tok, err := agent.GenerateToken()
		if err != nil {
			return out, fmt.Errorf("generate agent token: %w", err)
		}
		opts.AgentToken = tok
		out.GeneratedAgentToken = tok
	}

	binPath := opts.BinaryPath
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return out, fmt.Errorf("locate current executable: %w", err)
		}
		binPath = exe
	}

	sshBase := buildSSHArgs(opts)
	scpBase := buildSCPArgs(opts)

	// 1. Probe remote architecture and create a private mktemp staging dir
	remoteDir := "/tmp/noglass-bootstrap.dryrun"
	if !r.DryRun() {
		probeArgs := append(append([]string(nil), sshBase...), "--", opts.Target, "uname -s && uname -m && mktemp -d /tmp/noglass-bootstrap.XXXXXX")
		res, err := r.Run(ctx, "ssh", probeArgs...)
		if err != nil {
			return out, fmt.Errorf("ssh probe %s failed: %w (%s)", opts.Target, err, strings.TrimSpace(res.Stderr))
		}
		lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
		if len(lines) < 3 || strings.TrimSpace(lines[0]) != "Darwin" {
			return out, fmt.Errorf("remote host %s is not macOS (got %q)", opts.Target, strings.TrimSpace(res.Stdout))
		}
		remoteArch := mapArch(strings.TrimSpace(lines[1]))
		if opts.BinaryPath == "" && remoteArch != runtime.GOARCH {
			return out, fmt.Errorf("remote arch is %s but local noglass binary is %s; pass --binary bin/noglass-darwin-%s (run `make build-all`)", remoteArch, runtime.GOARCH, remoteArch)
		}
		remoteDir = strings.TrimSpace(lines[2])
		out.Steps = append(out.Steps, fmt.Sprintf("verified remote macOS (%s) & created staging dir", remoteArch))
	} else {
		out.Steps = append(out.Steps, fmt.Sprintf("would probe remote macOS architecture and create mktemp dir on %s", opts.Target))
	}

	// 2. Upload noglass binary & profile via scp
	scpBin := append(append([]string(nil), scpBase...), "--", binPath, fmt.Sprintf("%s:%s/noglass", opts.Target, remoteDir))
	if _, err := r.Mutate(ctx, "upload noglass binary", "scp", scpBin...); err != nil {
		return out, fmt.Errorf("upload binary: %w", err)
	}
	scpProf := append(append([]string(nil), scpBase...), "--", opts.ProfilePath, fmt.Sprintf("%s:%s/profile.yaml", opts.Target, remoteDir))
	if _, err := r.Mutate(ctx, "upload profile "+filepath.Base(opts.ProfilePath), "scp", scpProf...); err != nil {
		return out, fmt.Errorf("upload profile: %w", err)
	}

	// 3. Stage secrets in a local 0600 temp file and upload it (avoids exposing tokens in remote ps/argv)
	hasSecrets := opts.TailscaleAuthKey != "" || opts.AgentToken != ""
	if hasSecrets {
		if r.DryRun() {
			out.Steps = append(out.Steps, "would upload mode-0600 secrets.env (shredded after apply)")
		} else {
			localSecret, err := os.CreateTemp("", "noglass-secrets-*")
			if err != nil {
				return out, fmt.Errorf("create local temp secrets file: %w", err)
			}
			localSecretPath := localSecret.Name()
			defer os.Remove(localSecretPath)
			_ = localSecret.Chmod(0o600)
			var sb strings.Builder
			if opts.TailscaleAuthKey != "" {
				fmt.Fprintf(&sb, "export NOGLASS_TS_AUTHKEY=%s\n", shellQuote(opts.TailscaleAuthKey))
			}
			if opts.AgentToken != "" {
				fmt.Fprintf(&sb, "export NOGLASS_AGENT_TOKEN=%s\n", shellQuote(opts.AgentToken))
			}
			if _, err := localSecret.WriteString(sb.String()); err != nil {
				_ = localSecret.Close()
				return out, err
			}
			_ = localSecret.Close()

			scpSec := append(append([]string(nil), scpBase...), "--", localSecretPath, fmt.Sprintf("%s:%s/secrets.env", opts.Target, remoteDir))
			if _, err := r.Mutate(ctx, "upload 0600 secrets.env", "scp", scpSec...); err != nil {
				return out, fmt.Errorf("upload secrets: %w", err)
			}
		}
	}
	out.Steps = append(out.Steps, "uploaded noglass binary and "+filepath.Base(opts.ProfilePath))

	// 4. Execute remote install/apply/agent-install/doctor with trap cleanup & exact exit code propagation
	remoteCmd := BuildRemoteCommand(remoteDir, opts, hasSecrets)
	runArgs := append([]string{"-t"}, sshBase...)
	runArgs = append(runArgs, "--", opts.Target, remoteCmd)
	if err := r.MutateInteractive(ctx, "install and converge remote node", "ssh", runArgs...); err != nil {
		return out, fmt.Errorf("remote bootstrap failed: %w", err)
	}
	out.Steps = append(out.Steps, "converged remote node via noglass apply")
	if opts.InstallAgent {
		out.Steps = append(out.Steps, "installed authenticated noglass agent LaunchDaemon")
	}

	return out, nil
}

// BuildRemoteCommand constructs the shell script executed on the target MacBook.
// Secrets are sourced from a 0600 temp file (never placed on command-line argv),
// profile.yaml is installed root-only (0600), and `trap` ensures cleanup while preserving exit status.
func BuildRemoteCommand(remoteDir string, opts Options, hasSecrets bool) string {
	var lines []string
	lines = append(lines, fmt.Sprintf("STAGING=%s; trap 'rm -rf \"$STAGING\"' EXIT; set -eu", shellQuote(remoteDir)))
	if hasSecrets {
		lines = append(lines, `chmod 600 "$STAGING/secrets.env" && . "$STAGING/secrets.env" && rm -f "$STAGING/secrets.env"`)
	}
	lines = append(lines, `sudo install -d -m 0750 -o root -g wheel /etc/noglass /usr/local/libexec/noglass`)
	lines = append(lines, `sudo install -m 0755 -o root -g wheel "$STAGING/noglass" /usr/local/bin/noglass`)
	lines = append(lines, `sudo install -m 0755 -o root -g wheel "$STAGING/noglass" /usr/local/libexec/noglass/noglass`)
	lines = append(lines, `sudo install -m 0600 -o root -g wheel "$STAGING/profile.yaml" /etc/noglass/profile.yaml`)

	applyCmd := `sudo -E /usr/local/libexec/noglass/noglass apply -f /etc/noglass/profile.yaml`
	if opts.Hostname != "" {
		applyCmd += " --hostname " + shellQuote(opts.Hostname)
	}
	lines = append(lines, applyCmd)

	if opts.InstallAgent {
		lines = append(lines, `sudo -E /usr/local/libexec/noglass/noglass agent install --binary /usr/local/libexec/noglass/noglass -f /etc/noglass/profile.yaml`)
	}
	if !opts.SkipDoctor {
		lines = append(lines, `/usr/local/bin/noglass doctor`)
	}

	return strings.Join(lines, "; ")
}

func buildSSHArgs(opts Options) []string {
	// StrictHostKeyChecking=accept-new uses Trust-On-First-Use (TOFU) for fresh Day-1 LAN hosts.
	args := []string{"-o", "StrictHostKeyChecking=accept-new"}
	if opts.Port > 0 {
		args = append(args, "-p", fmt.Sprintf("%d", opts.Port))
	}
	if opts.IdentityFile != "" {
		args = append(args, "-i", opts.IdentityFile)
	}
	return args
}

func buildSCPArgs(opts Options) []string {
	args := []string{"-o", "StrictHostKeyChecking=accept-new"}
	if opts.Port > 0 {
		args = append(args, "-P", fmt.Sprintf("%d", opts.Port))
	}
	if opts.IdentityFile != "" {
		args = append(args, "-i", opts.IdentityFile)
	}
	return args
}

func mapArch(unameM string) string {
	switch unameM {
	case "arm64", "aarch64":
		return "arm64"
	case "x86_64":
		return "amd64"
	default:
		return unameM
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
