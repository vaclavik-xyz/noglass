package sysinfo

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Hardware identifies the machine for inventory and rental decisions. All of
// it comes from ioreg/sysctl (about 30 ms in total, no network, no
// system_profiler) and is static while the host runs.
type Hardware struct {
	// ProductName is Apple's marketing name, e.g. "MacBook Pro (14-inch, Nov
	// 2024)". Apple Silicon exposes it in the IODeviceTree; Intel Macs do not.
	ProductName     string `json:"product_name,omitempty"`
	Family          string `json:"family,omitempty"`    // MacBook Pro, MacBook Air, Mac mini, ...
	SizeInch        string `json:"size_inch,omitempty"` // "14", "13.6"
	Year            string `json:"year,omitempty"`
	Chip            string `json:"chip,omitempty"` // "M4", "M1 Pro", "i7-9750H"
	PerfCores       int    `json:"perf_cores,omitempty"`
	EffCores        int    `json:"eff_cores,omitempty"`
	GPUCores        int    `json:"gpu_cores,omitempty"`
	PartNumber      string `json:"part_number,omitempty"`      // "MW2U3CZ/A"
	RegulatoryModel string `json:"regulatory_model,omitempty"` // "A3112"
	Serial          string `json:"serial,omitempty"`
	StorageBytes    uint64 `json:"storage_bytes,omitempty"` // internal disk0 size
	// Summary and Identity are the human-readable spec and identifier lines
	// (see Info.HardwareSummary/HardwareIdentity), precomputed for the web
	// dashboard so it does not re-implement the formatting.
	Summary  string `json:"summary,omitempty"`
	Identity string `json:"identity,omitempty"`
}

var (
	reIORegStr     = regexp.MustCompile(`^"([A-Za-z0-9_-]+)"\s*=\s*<"(.*)">$`)
	reIORegHex     = regexp.MustCompile(`^"([A-Za-z0-9_-]+)"\s*=\s*<([0-9a-fA-F]*)>$`)
	reIORegPlain   = regexp.MustCompile(`^"([A-Za-z0-9_-]+)"\s*=\s*"(.*)"$`)
	reIORegInt     = regexp.MustCompile(`^"([A-Za-z0-9_-]+)"\s*=\s*(\d+)$`)
	reProductSize  = regexp.MustCompile(`(\d+(?:\.\d+)?)-inch`)
	reProductYear  = regexp.MustCompile(`(\d{4})\)`)
	reDiskSizeByte = regexp.MustCompile(`Disk Size:.*\((\d+) Bytes\)`)
	reIntelChip    = regexp.MustCompile(`\b(i[3579]-\w+|Xeon[^@]*?)\s*(?:CPU|@|$)`)
)

// parseIORegProps flattens `ioreg -r … -d1` text output into strings. Data
// blobs holding NUL-padded ASCII (model-number, region-info) are decoded.
func parseIORegProps(out string) map[string]string {
	props := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		trim := strings.TrimSpace(line)
		var k, v string
		if m := reIORegStr.FindStringSubmatch(trim); m != nil {
			k, v = m[1], m[2]
		} else if m := reIORegPlain.FindStringSubmatch(trim); m != nil {
			k, v = m[1], m[2]
		} else if m := reIORegInt.FindStringSubmatch(trim); m != nil {
			k, v = m[1], m[2]
		} else if m := reIORegHex.FindStringSubmatch(trim); m != nil {
			b, err := hex.DecodeString(m[2])
			if err != nil {
				continue
			}
			s := strings.TrimRight(string(b), "\x00")
			if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
				continue
			}
			k, v = m[1], s
		} else {
			continue
		}
		if _, dup := props[k]; !dup {
			props[k] = v
		}
	}
	return props
}

// collectHardware fills Hardware from IODeviceTree "product", the platform
// expert, the GPU accelerator and sysctl perf levels. Missing sources (Intel
// Macs, VMs) just leave fields empty.
func collectHardware(ctx context.Context, r execx.Runner, model, cpuBrand string) Hardware {
	var hw Hardware
	product := map[string]string{}
	if res, err := r.Run(ctx, "ioreg", "-p", "IODeviceTree", "-rd1", "-n", "product"); err == nil {
		product = parseIORegProps(res.Stdout)
	}
	platform := map[string]string{}
	if res, err := r.Run(ctx, "ioreg", "-rd1", "-c", "IOPlatformExpertDevice"); err == nil {
		platform = parseIORegProps(res.Stdout)
	}
	if res, err := r.Run(ctx, "ioreg", "-rd1", "-c", "AGXAccelerator"); err == nil {
		if n, err := strconv.Atoi(parseIORegProps(res.Stdout)["gpu-core-count"]); err == nil {
			hw.GPUCores = n
		}
	}
	if res, err := r.Run(ctx, "sysctl", "-n", "hw.perflevel0.physicalcpu", "hw.perflevel1.physicalcpu"); err == nil {
		f := strings.Fields(res.Stdout)
		if len(f) == 2 {
			hw.PerfCores, _ = strconv.Atoi(f[0])
			hw.EffCores, _ = strconv.Atoi(f[1])
		}
	}

	hw.ProductName = product["product-name"]
	hw.Serial = platform["IOPlatformSerialNumber"]
	hw.RegulatoryModel = platform["regulatory-model-number"]
	if pn := platform["model-number"]; pn != "" {
		hw.PartNumber = pn + platform["region-info"]
	}
	if m := reProductSize.FindStringSubmatch(hw.ProductName); m != nil {
		hw.SizeInch = m[1]
	}
	if m := reProductYear.FindStringSubmatch(hw.ProductName); m != nil {
		hw.Year = m[1]
	}
	hw.Family = familyOf(hw.ProductName, model)
	hw.Chip = chipOf(product["product-soc-name"], cpuBrand)
	return hw
}

// families maps marketing-name and legacy model-identifier prefixes
// ("MacBookPro16,1") to the family. Plain "MacBook" must come after every
// longer MacBook prefix or it would swallow them.
var families = []struct{ prefix, family string }{
	{"MacBook Pro", "MacBook Pro"}, {"MacBook Air", "MacBook Air"},
	{"MacBookPro", "MacBook Pro"}, {"MacBookAir", "MacBook Air"}, {"MacBook", "MacBook"},
	{"Mac mini", "Mac mini"}, {"Macmini", "Mac mini"}, {"Mac Studio", "Mac Studio"},
	{"Mac Pro", "Mac Pro"}, {"MacPro", "Mac Pro"}, {"iMac", "iMac"}, {"VirtualMac", "Virtual Mac"},
}

func familyOf(productName, model string) string {
	for _, src := range []string{productName, model} {
		for _, f := range families {
			if strings.HasPrefix(src, f.prefix) {
				return f.family
			}
		}
	}
	return ""
}

// chipOf shortens "Apple M4 Pro" to "M4 Pro" and an Intel brand string to
// its model ("i7-9750H").
func chipOf(socName, cpuBrand string) string {
	for _, s := range []string{socName, cpuBrand} {
		if strings.HasPrefix(s, "Apple ") {
			return strings.TrimPrefix(s, "Apple ")
		}
	}
	if m := reIntelChip.FindStringSubmatch(cpuBrand); m != nil {
		return strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(cpuBrand)
}

// parseDiskSizeBytes reads "Disk Size: 500.3 GB (500277792768 Bytes)" from
// `diskutil info disk0`.
func parseDiskSizeBytes(out string) uint64 {
	if m := reDiskSizeByte.FindStringSubmatch(out); m != nil {
		v, _ := strconv.ParseUint(m[1], 10, 64)
		return v
	}
	return 0
}

// storageTiers are Apple's sold SSD sizes in GB. Disks report decimal bytes
// minus overhead (a "512 GB" SSD reads 500.3 GB), so the label snaps to the
// nearest tier instead of printing 500.
var storageTiers = []int{64, 128, 256, 512, 1024, 2048, 4096, 8192}

// StorageLabel is the marketing SSD size: "512", "1T", "2T" (empty if unknown).
func StorageLabel(bytes uint64) string {
	if bytes == 0 {
		return ""
	}
	gb := float64(bytes) / 1e9
	best, bestDist := storageTiers[0], math.Inf(1)
	for _, t := range storageTiers {
		if d := math.Abs(math.Log(gb / float64(t))); d < bestDist {
			best, bestDist = t, d
		}
	}
	if best >= 1024 {
		return fmt.Sprintf("%dT", best/1024)
	}
	return strconv.Itoa(best)
}

// familyAbbrev is the compact family used by the {family} token.
var familyAbbrev = map[string]string{
	"MacBook Pro": "MBP", "MacBook Air": "MBA", "MacBook": "MB", "Mac mini": "mini",
	"Mac Studio": "Studio", "Mac Pro": "MacPro", "iMac": "iMac", "Virtual Mac": "VM",
}

// DefaultHardwareFormat renders e.g. `MBP 14" M4 16/512`.
const DefaultHardwareFormat = `{family} {size} {chip} {ram}/{ssd}`

// HardwareTokens returns the values a hardware label template can use.
// Unknown values are empty; Format drops the separators they leave behind.
func (i Info) HardwareTokens() map[string]string {
	h := i.Hardware
	size := ""
	if h.SizeInch != "" {
		size = h.SizeInch + `"`
	}
	ram := ""
	if i.MemoryGB > 0 {
		ram = strconv.Itoa(int(math.Round(i.MemoryGB)))
	}
	cores := ""
	if h.PerfCores > 0 {
		cores = fmt.Sprintf("%dP+%dE", h.PerfCores, h.EffCores)
	} else if i.CPUCores > 0 {
		cores = strconv.Itoa(i.CPUCores)
	}
	gpu := ""
	if h.GPUCores > 0 {
		gpu = strconv.Itoa(h.GPUCores)
	}
	name := h.ProductName
	if name == "" {
		name = h.Family
	}
	return map[string]string{
		"family":   familyAbbrev[h.Family],
		"Family":   h.Family,
		"name":     name,
		"size":     size,
		"year":     h.Year,
		"chip":     h.Chip,
		"cores":    cores,
		"gpu":      gpu,
		"ram":      ram,
		"ssd":      StorageLabel(h.StorageBytes),
		"model":    i.Model,
		"part":     h.PartNumber,
		"a":        h.RegulatoryModel,
		"serial":   h.Serial,
		"hostname": i.Hostname,
	}
}

var reToken = regexp.MustCompile(`\{([A-Za-z]+)\}`)

// ValidateHardwareFormat rejects templates with unknown {tokens}.
func ValidateHardwareFormat(tmpl string) error {
	known := Info{}.HardwareTokens()
	for _, m := range reToken.FindAllStringSubmatch(tmpl, -1) {
		if _, ok := known[m[1]]; !ok {
			names := make([]string, 0, len(known))
			for k := range known {
				names = append(names, "{"+k+"}")
			}
			sort.Strings(names)
			return fmt.Errorf("unknown token {%s} in hardware format; available: %s", m[1], strings.Join(names, " "))
		}
	}
	return nil
}

var (
	reMultiSpace = regexp.MustCompile(`\s{2,}`)
	reDanglingSl = regexp.MustCompile(`(^|\s)/|/(\s|$)`)
)

// HardwareLabel renders tmpl (DefaultHardwareFormat when empty) for this
// host. Missing values collapse cleanly: `MBP M4 16/512` without a size,
// `MBP 14" M4 16` without a disk size.
func (i Info) HardwareLabel(tmpl string) string {
	if tmpl == "" {
		tmpl = DefaultHardwareFormat
	}
	tok := i.HardwareTokens()
	out := reToken.ReplaceAllStringFunc(tmpl, func(t string) string {
		return tok[t[1:len(t)-1]]
	})
	out = reDanglingSl.ReplaceAllString(out, "$1$2")
	return strings.TrimSpace(reMultiSpace.ReplaceAllString(out, " "))
}

// HardwareSummary is the full spec line, e.g.
// "MacBook Pro (14-inch, Nov 2024) · M4 (4P+6E CPU, 10-core GPU) · 16 GB · 512 GB SSD".
func (i Info) HardwareSummary() string {
	t := i.HardwareTokens()
	var parts []string
	if t["name"] != "" {
		parts = append(parts, t["name"])
	}
	chip := t["chip"]
	var chipBits []string
	if t["cores"] != "" {
		chipBits = append(chipBits, t["cores"]+" CPU")
	}
	if t["gpu"] != "" {
		chipBits = append(chipBits, t["gpu"]+"-core GPU")
	}
	if len(chipBits) > 0 {
		chip = strings.TrimSpace(chip + " (" + strings.Join(chipBits, ", ") + ")")
	}
	if chip != "" {
		parts = append(parts, chip)
	}
	if t["ram"] != "" {
		parts = append(parts, t["ram"]+" GB")
	}
	if ssd := t["ssd"]; ssd != "" {
		if strings.HasSuffix(ssd, "T") {
			parts = append(parts, strings.TrimSuffix(ssd, "T")+" TB SSD")
		} else {
			parts = append(parts, ssd+" GB SSD")
		}
	}
	return strings.Join(parts, " · ")
}

// HardwareIdentity lists the identifiers used for inventory, e.g.
// "Mac16,1 · A3112 · MW2U3CZ/A · S/N M623HXMFCW".
func (i Info) HardwareIdentity() string {
	t := i.HardwareTokens()
	var parts []string
	for _, k := range []string{"model", "a", "part"} {
		if t[k] != "" {
			parts = append(parts, t[k])
		}
	}
	if t["serial"] != "" {
		parts = append(parts, "S/N "+t["serial"])
	}
	return strings.Join(parts, " · ")
}
