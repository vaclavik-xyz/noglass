package tart

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// AppleEULAMaxMacOSVMs is the Apple Virtualization.framework concurrent macOS guest cap.
const AppleEULAMaxMacOSVMs = 2

// VM describes a single Tart virtual machine from `tart list --format json`.
type VM struct {
	Source  string `json:"Source" yaml:"source"`
	Name    string `json:"Name" yaml:"name"`
	OS      string `json:"OS,omitempty" yaml:"os,omitempty"` // populated from list or `tart get`
	DiskGB  int    `json:"Disk" yaml:"disk"`
	SizeGB  int    `json:"Size" yaml:"size"`
	State   string `json:"State" yaml:"state"` // "running" or "stopped"
	Running bool   `json:"Running" yaml:"running"`
	IP      string `json:"ip,omitempty" yaml:"ip,omitempty"`
}

// Status summarizes Tart availability and active VM utilization on a host.
type Status struct {
	Installed       bool   `json:"installed"`
	BinaryPath      string `json:"binary_path,omitempty"`
	TotalVMs        int    `json:"total_vms"`
	RunningVMs      int    `json:"running_vms"`
	RunningMacOSVMs int    `json:"running_macos_vms"`
	RunningLinuxVMs int    `json:"running_linux_vms"`
	MaxMacOSVMs     int    `json:"max_macos_vms"`
	VMs             []VM   `json:"vms,omitempty"`
}

// FindBinary locates the `tart` CLI.
func FindBinary(r execx.Runner) (string, error) {
	if p, err := r.LookPath("tart"); err == nil {
		return p, nil
	}
	for _, c := range []string{"/opt/homebrew/bin/tart", "/usr/local/bin/tart"} {
		if _, err := r.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("tart binary not found (install via `brew install cirruslabs/cli/tart`)")
}

// Inspect checks whether Tart is installed and lists all local/OCI VMs and counts.
func Inspect(ctx context.Context, r execx.Runner) Status {
	st := Status{MaxMacOSVMs: AppleEULAMaxMacOSVMs}
	bin, err := FindBinary(r)
	if err != nil {
		return st
	}
	st.Installed = true
	st.BinaryPath = bin

	res, err := r.Run(ctx, bin, "list", "--format", "json")
	if err != nil || strings.TrimSpace(res.Stdout) == "" {
		return st
	}

	vms, err := ParseListJSON(res.Stdout)
	if err != nil {
		return st
	}
	st.VMs = vms
	st.TotalVMs = len(vms)
	for i := range st.VMs {
		vm := &st.VMs[i]
		// `tart list --format json` omits OS on some Tart versions; fall back to `tart get --format json`.
		if vm.OS == "" && vm.Name != "" {
			if getRes, gerr := r.Run(ctx, bin, "get", vm.Name, "--format", "json"); gerr == nil {
				vm.OS = parseGetOS(getRes.Stdout)
			}
		}
		if vm.Running || strings.EqualFold(vm.State, "running") {
			vm.Running = true
			st.RunningVMs++
			if strings.EqualFold(vm.OS, "darwin") || vm.OS == "" {
				// Conservatively count unknown-OS running VMs against macOS cap only when explicitly darwin,
				// or treat darwin as macOS and linux as Linux.
				if strings.EqualFold(vm.OS, "darwin") {
					st.RunningMacOSVMs++
				}
			} else {
				st.RunningLinuxVMs++
			}
			ipCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			if ipRes, err := r.Run(ipCtx, bin, "ip", "--wait", "1", vm.Name); err == nil {
				vm.IP = strings.TrimSpace(ipRes.Stdout)
			}
			cancel()
		}
	}
	return st
}

// ParseListJSON parses `tart list --format json` output tolerantly across Tart CLI versions.
func ParseListJSON(raw string) ([]VM, error) {
	var rawItems []map[string]any
	if err := json.Unmarshal([]byte(raw), &rawItems); err != nil {
		return nil, fmt.Errorf("parse tart list JSON: %w", err)
	}
	vms := make([]VM, 0, len(rawItems))
	for _, m := range rawItems {
		vm := VM{
			Source: strField(m, "Source"),
			Name:   strField(m, "Name"),
			OS:     strField(m, "OS"),
			State:  strField(m, "State"),
			DiskGB: intField(m, "Disk"),
			SizeGB: intField(m, "Size"),
		}
		if b, ok := m["Running"].(bool); ok {
			vm.Running = b
		}
		if strings.EqualFold(vm.State, "running") {
			vm.Running = true
		}
		if vm.Name != "" {
			vms = append(vms, vm)
		}
	}
	return vms, nil
}

func parseGetOS(raw string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return ""
	}
	return strField(m, "OS")
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func intField(m map[string]any, key string) int {
	if v, ok := m[key].(float64); ok {
		return int(v)
	}
	return 0
}

// Clone clones a base OCI or local image into a new named VM.
func Clone(ctx context.Context, r execx.Runner, sourceImage, vmName string) error {
	if strings.TrimSpace(sourceImage) == "" || strings.TrimSpace(vmName) == "" {
		return fmt.Errorf("both source image and vm name are required")
	}
	bin, err := FindBinary(r)
	if err != nil {
		if r.DryRun() {
			bin = "tart"
		} else {
			return err
		}
	}
	_, err = r.Mutate(ctx, "clone Tart VM "+vmName, bin, "clone", sourceImage, vmName)
	return err
}

// SetResources configures CPU and memory (in MB) for a Tart VM before starting it.
func SetResources(ctx context.Context, r execx.Runner, vmName string, cpuCores, memoryMB int) error {
	bin, err := FindBinary(r)
	if err != nil {
		if r.DryRun() {
			bin = "tart"
		} else {
			return err
		}
	}
	args := []string{"set", vmName}
	if cpuCores > 0 {
		args = append(args, "--cpu", fmt.Sprintf("%d", cpuCores))
	}
	if memoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%d", memoryMB))
	}
	if len(args) == 2 {
		return nil
	}
	_, err = r.Mutate(ctx, "configure Tart VM resources", bin, args...)
	return err
}

// LogFilePath returns a safe, private log file path (never world-writable /tmp).
func LogFilePath(isRoot bool, vmName string) string {
	name := "tart-" + sanitizeFilePart(vmName) + ".log"
	if isRoot {
		return filepath.Join("/var/log/noglass", name)
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Library", "Logs", "noglass", name)
	}
	return filepath.Join("/var/log/noglass", name)
}

// StartHeadless launches a Tart VM detached in its own session (`Setsid: true`) without
// graphics (`--no-graphics`) after enforcing the Apple EULA 2-macOS-VM concurrent limit.
func StartHeadless(ctx context.Context, r execx.Runner, vmName string, maxMacOS int) error {
	if maxMacOS <= 0 || maxMacOS > AppleEULAMaxMacOSVMs {
		maxMacOS = AppleEULAMaxMacOSVMs
	}
	st := Inspect(ctx, r)
	if !st.Installed && !r.DryRun() {
		return fmt.Errorf("tart is not installed")
	}
	bin := st.BinaryPath
	if bin == "" {
		bin = "tart"
	}

	for _, vm := range st.VMs {
		if vm.Name == vmName {
			if vm.Running {
				return nil
			}
			if strings.EqualFold(vm.OS, "darwin") && st.RunningMacOSVMs >= maxMacOS {
				return fmt.Errorf("cannot start macOS VM %q: %d/%d macOS VMs already running (Apple EULA limit)", vmName, st.RunningMacOSVMs, maxMacOS)
			}
			break
		}
	}

	logPath := LogFilePath(r.IsRoot(), vmName)
	if r.DryRun() {
		_, err := r.Mutate(ctx, "start detached Tart VM "+vmName, bin, "run", "--no-graphics", vmName)
		return err
	}

	if err := os.MkdirAll(filepath.Dir(logPath), 0o750); err != nil {
		return fmt.Errorf("create tart log dir: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("open tart log %s: %w", logPath, err)
	}

	cmd := exec.Command(bin, "run", "--no-graphics", vmName)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("start tart VM %s: %w", vmName, err)
	}
	_ = logFile.Close()
	_ = cmd.Process.Release()
	return nil
}

// Stop gracefully stops a running Tart VM.
func Stop(ctx context.Context, r execx.Runner, vmName string) error {
	bin, err := FindBinary(r)
	if err != nil {
		if r.DryRun() {
			bin = "tart"
		} else {
			return err
		}
	}
	_, err = r.Mutate(ctx, "stop Tart VM "+vmName, bin, "stop", vmName)
	return err
}

// StopAllRunning gracefully stops all running Tart VMs (used by Smart UPS pre-shutdown hook).
func StopAllRunning(ctx context.Context, r execx.Runner) []string {
	st := Inspect(ctx, r)
	if !st.Installed {
		return nil
	}
	var stopped []string
	for _, vm := range st.VMs {
		if vm.Running {
			vmCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if err := Stop(vmCtx, r, vm.Name); err == nil {
				stopped = append(stopped, vm.Name)
			}
			cancel()
		}
	}
	return stopped
}

// Delete removes a Tart VM.
func Delete(ctx context.Context, r execx.Runner, vmName string) error {
	bin, err := FindBinary(r)
	if err != nil {
		if r.DryRun() {
			bin = "tart"
		} else {
			return err
		}
	}
	_, err = r.Mutate(ctx, "delete Tart VM "+vmName, bin, "delete", vmName)
	return err
}

func sanitizeFilePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "vm"
	}
	return b.String()
}
