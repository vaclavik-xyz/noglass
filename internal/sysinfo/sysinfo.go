package sysinfo

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Info contains hardware, OS, security, and storage telemetry for a macOS node.
type Info struct {
	Hostname         string     `json:"hostname"`
	Model            string     `json:"model"`
	Arch             string     `json:"arch"`
	AppleSilicon     bool       `json:"apple_silicon"`
	CPU              string     `json:"cpu"`
	CPUCores         int        `json:"cpu_cores"`
	MemoryBytes      uint64     `json:"memory_bytes"`
	MemoryGB         float64    `json:"memory_gb"`
	MacOSVersion     string     `json:"macos_version"`
	MacOSBuild       string     `json:"macos_build"`
	MacOSMajor       int        `json:"macos_major"`
	TahoePrebootSSH  bool       `json:"tahoe_preboot_ssh_supported"`
	Uptime           string     `json:"uptime"`
	LoadAvg          string     `json:"load_avg"`
	FileVaultEnabled *bool      `json:"filevault_enabled"`
	FileVaultRaw     string     `json:"filevault_raw"`
	Disk             DiskHealth `json:"disk"`
	Hardware         Hardware   `json:"hardware"`
}

// DiskHealth reports root volume usage and NVMe SMART wear when available.
type DiskHealth struct {
	Device          string `json:"device,omitempty"`
	SMARTStatus     string `json:"smart_status,omitempty"` // Verified / Failing / Unknown
	PercentageUsed  *int   `json:"percentage_used,omitempty"`
	TempCelsius     *int   `json:"temp_celsius,omitempty"`
	PowerOnHours    *int   `json:"power_on_hours,omitempty"`
	RootFreePercent *int   `json:"root_free_percent,omitempty"`
	RootFreeGB      string `json:"root_free_gb,omitempty"`
}

// Collect gathers read-only host details from macOS CLI utilities.
func Collect(ctx context.Context, r execx.Runner) Info {
	info := Info{
		Arch:         runtime.GOARCH,
		AppleSilicon: runtime.GOARCH == "arm64",
	}

	if h, err := os.Hostname(); err == nil {
		info.Hostname = h
	}
	if res, err := r.Run(ctx, "scutil", "--get", "LocalHostName"); err == nil && strings.TrimSpace(res.Stdout) != "" {
		info.Hostname = strings.TrimSpace(res.Stdout)
	}

	if res, err := r.Run(ctx, "sysctl", "-n", "hw.model", "machdep.cpu.brand_string", "hw.memsize", "hw.ncpu"); err == nil {
		lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
		if len(lines) >= 1 {
			info.Model = strings.TrimSpace(lines[0])
		}
		if len(lines) >= 2 {
			info.CPU = strings.TrimSpace(lines[1])
		}
		if len(lines) >= 3 {
			if mem, err := strconv.ParseUint(strings.TrimSpace(lines[2]), 10, 64); err == nil {
				info.MemoryBytes = mem
				info.MemoryGB = float64(mem) / (1024 * 1024 * 1024)
			}
		}
		if len(lines) >= 4 {
			if cores, err := strconv.Atoi(strings.TrimSpace(lines[3])); err == nil {
				info.CPUCores = cores
			}
		}
	}

	if res, err := r.Run(ctx, "sw_vers", "-productVersion"); err == nil {
		info.MacOSVersion = strings.TrimSpace(res.Stdout)
		info.MacOSMajor = ParseMajorVersion(info.MacOSVersion)
	}
	if res, err := r.Run(ctx, "sw_vers", "-buildVersion"); err == nil {
		info.MacOSBuild = strings.TrimSpace(res.Stdout)
	}
	info.TahoePrebootSSH = info.AppleSilicon && info.MacOSMajor >= 26

	if res, err := r.Run(ctx, "uptime"); err == nil {
		info.Uptime, info.LoadAvg = ParseUptime(res.Stdout)
	}

	if res, err := r.Run(ctx, "fdesetup", "status"); err == nil {
		info.FileVaultRaw = strings.TrimSpace(res.Stdout)
		fv := ParseFileVault(res.Stdout)
		info.FileVaultEnabled = fv
	}

	var diskBytes uint64
	info.Disk, diskBytes = collectDiskHealth(ctx, r)
	info.Hardware = collectHardware(ctx, r, info.Model, info.CPU)
	info.Hardware.StorageBytes = diskBytes
	info.Hardware.Summary = info.HardwareSummary()
	info.Hardware.Identity = info.HardwareIdentity()
	return info
}

// ParseMajorVersion extracts the leading integer from a macOS version string like "26.6.1" or "15.3".
func ParseMajorVersion(v string) int {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	part := strings.SplitN(v, ".", 2)[0]
	n, err := strconv.Atoi(part)
	if err != nil {
		return 0
	}
	return n
}

// ParseFileVault parses `fdesetup status` output.
func ParseFileVault(out string) *bool {
	lower := strings.ToLower(strings.TrimSpace(out))
	if strings.Contains(lower, "filevault is on") {
		b := true
		return &b
	}
	if strings.Contains(lower, "filevault is off") {
		b := false
		return &b
	}
	return nil
}

// ParseUptime extracts the human uptime snippet and load averages from `uptime`.
func ParseUptime(out string) (uptimeStr string, loadAvg string) {
	line := strings.TrimSpace(out)
	if idx := strings.Index(line, "up "); idx >= 0 {
		rest := line[idx+3:]
		if userIdx := strings.Index(rest, " user"); userIdx >= 0 {
			// trim trailing ", N" before " user"
			beforeUsers := rest[:userIdx]
			if comma := strings.LastIndex(beforeUsers, ","); comma >= 0 {
				uptimeStr = strings.TrimSpace(beforeUsers[:comma])
			} else {
				uptimeStr = strings.TrimSpace(beforeUsers)
			}
		} else if loadIdx := strings.Index(rest, "load average"); loadIdx >= 0 {
			uptimeStr = strings.Trim(strings.TrimSpace(rest[:loadIdx]), ",")
		}
	}
	for _, marker := range []string{"load averages:", "load average:"} {
		if idx := strings.Index(line, marker); idx >= 0 {
			loadAvg = strings.TrimSpace(line[idx+len(marker):])
			break
		}
	}
	return uptimeStr, loadAvg
}

// collectDiskHealth also returns the internal disk's size in bytes (0 if
// unknown) from the same diskutil call, for Hardware.StorageBytes.
func collectDiskHealth(ctx context.Context, r execx.Runner) (DiskHealth, uint64) {
	dh := DiskHealth{Device: "disk0"}
	var sizeBytes uint64

	// Root volume free space via df -k /
	if res, err := r.Run(ctx, "df", "-k", "/"); err == nil {
		lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
		if len(lines) >= 2 {
			fields := strings.Fields(lines[1])
			if len(fields) >= 5 {
				availKB, errA := strconv.ParseFloat(fields[3], 64)
				capStr := strings.TrimSuffix(fields[4], "%")
				usedPct, errU := strconv.Atoi(capStr)
				if errA == nil {
					dh.RootFreeGB = fmt.Sprintf("%.1f GB", availKB/(1024*1024))
				}
				if errU == nil {
					freePct := 100 - usedPct
					dh.RootFreePercent = &freePct
				}
			}
		}
	}

	// Basic SMART status via diskutil info disk0 (works without smartmontools)
	if res, err := r.Run(ctx, "diskutil", "info", "disk0"); err == nil {
		sizeBytes = parseDiskSizeBytes(res.Stdout)
		for _, line := range strings.Split(res.Stdout, "\n") {
			if strings.Contains(line, "SMART Status:") {
				parts := strings.SplitN(line, ":", 2)
				if len(parts) == 2 {
					dh.SMARTStatus = strings.TrimSpace(parts[1])
				}
			}
		}
	}

	// Rich NVMe wear metrics via smartctl -j if installed (brew install smartmontools)
	if smartctl, err := r.LookPath("smartctl"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if res, err := r.Run(cctx, smartctl, "-a", "-j", "/dev/disk0"); err == nil || res.Stdout != "" {
			parseSmartctlJSON(res.Stdout, &dh)
		}
	}

	return dh, sizeBytes
}

type smartctlOutput struct {
	SmartStatus struct {
		Passed *bool `json:"passed"`
	} `json:"smart_status"`
	NVMeHealth struct {
		PercentageUsed *int `json:"percentage_used"`
		Temperature    *int `json:"temperature"`
		PowerOnHours   *int `json:"power_on_hours"`
	} `json:"nvme_smart_health_information_log"`
}

func parseSmartctlJSON(raw string, dh *DiskHealth) {
	var out smartctlOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return
	}
	if out.SmartStatus.Passed != nil {
		if *out.SmartStatus.Passed {
			dh.SMARTStatus = "Verified"
		} else {
			dh.SMARTStatus = "Failing"
		}
	}
	if out.NVMeHealth.PercentageUsed != nil {
		dh.PercentageUsed = out.NVMeHealth.PercentageUsed
	}
	if out.NVMeHealth.Temperature != nil {
		dh.TempCelsius = out.NVMeHealth.Temperature
	}
	if out.NVMeHealth.PowerOnHours != nil {
		dh.PowerOnHours = out.NVMeHealth.PowerOnHours
	}
}
