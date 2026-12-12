package sysinfo

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Trimmed from a MacBook Pro 14" M4 (Mac16,1, macOS 26.7); serial numbers
// are replaced with fakes because this repository is public.
const (
	ioregProduct = `+-o product  <class IOPlatformDevice, id 0x1000002e1, registered, matched, active>
    {
      "fdr-product-type" = <"Mac16,1">
      "product-name" = <"MacBook Pro (14-inch, Nov 2024)">
      "product-id" = <dce55e3a09f3162652f76f44f152f91ead498cf1>
      "product-soc-name" = <"Apple M4">
      "upgradeable-memory" = <00000000>
      "name" = <"product">
    }
`
	ioregPlatform = `+-o J604AP  <class IOPlatformExpertDevice, id 0x100000117, registered, matched, active>
    {
      "manufacturer" = <"Apple Inc.">
      "serial-number" = <46414b4553455249414c0000000000000000000000000000>
      "region-info" = <435a2f4100000000000000000000000000000000000000000000000000000000>
      "IOPlatformSerialNumber" = "FAKESERIAL"
      "regulatory-model-number" = <4133313132000000000000000000000000000000000000000000000000000000>
      "model" = <"Mac16,1">
      "model-number" = <4d57325533000000000000000000000000000000000000000000000000000000>
    }
`
	ioregGPU = `+-o AGXAcceleratorG16G  <class AGXAcceleratorG16G>
    {
      "model" = "Apple M4"
      "gpu-core-count" = 10
    }
`
	diskutilDisk0 = `   Device Identifier:         disk0
   Device / Media Name:       APPLE SSD AP0512Z
   Disk Size:                 500.3 GB (500277792768 Bytes) (exactly 977105064 512-Byte-Units)
   SMART Status:              Verified
`
)

type hwRunner struct{ out map[string]string }

func (f hwRunner) Run(_ context.Context, name string, args ...string) (execx.CmdResult, error) {
	if o, ok := f.out[strings.Join(append([]string{name}, args...), " ")]; ok {
		return execx.CmdResult{Stdout: o}, nil
	}
	return execx.CmdResult{ExitCode: 1}, errors.New("not found")
}
func (hwRunner) Mutate(context.Context, string, string, ...string) (execx.CmdResult, error) {
	return execx.CmdResult{}, nil
}
func (hwRunner) MutateInteractive(context.Context, string, string, ...string) error { return nil }
func (hwRunner) WriteFile(string, []byte, fs.FileMode) error                        { return nil }
func (hwRunner) WriteFileOwned(string, []byte, fs.FileMode, fs.FileMode, int, int) error {
	return nil
}
func (hwRunner) ReadFile(string) ([]byte, error)  { return nil, fs.ErrNotExist }
func (hwRunner) Stat(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
func (hwRunner) LookPath(string) (string, error)  { return "", fs.ErrNotExist }
func (hwRunner) IsRoot() bool                     { return false }
func (hwRunner) DryRun() bool                     { return true }
func (hwRunner) Actions() []string                { return nil }

func m4Runner() hwRunner {
	return hwRunner{out: map[string]string{
		"sysctl -n hw.model machdep.cpu.brand_string hw.memsize hw.ncpu": "Mac16,1\nApple M4\n17179869184\n10\n",
		"ioreg -p IODeviceTree -rd1 -n product":                          ioregProduct,
		"ioreg -rd1 -c IOPlatformExpertDevice":                           ioregPlatform,
		"ioreg -rd1 -c AGXAccelerator":                                   ioregGPU,
		"sysctl -n hw.perflevel0.physicalcpu hw.perflevel1.physicalcpu":  "4\n6\n",
		"diskutil info disk0":                                            diskutilDisk0,
	}}
}

func TestCollectHardwareM4(t *testing.T) {
	info := Collect(context.Background(), m4Runner())
	h := info.Hardware
	want := Hardware{
		ProductName: "MacBook Pro (14-inch, Nov 2024)", Family: "MacBook Pro", SizeInch: "14", Year: "2024",
		Chip: "M4", PerfCores: 4, EffCores: 6, GPUCores: 10, PartNumber: "MW2U3CZ/A",
		RegulatoryModel: "A3112", Serial: "FAKESERIAL", StorageBytes: 500277792768,
	}
	got := h
	got.Summary, got.Identity = "", ""
	if got != want {
		t.Fatalf("hardware:\n got %+v\nwant %+v", got, want)
	}
	if h.Summary != "MacBook Pro (14-inch, Nov 2024) · M4 (4P+6E CPU, 10-core GPU) · 16 GB · 512 GB SSD" {
		t.Errorf("summary %q", h.Summary)
	}
	if h.Identity != "Mac16,1 · A3112 · MW2U3CZ/A · S/N FAKESERIAL" {
		t.Errorf("identity %q", h.Identity)
	}
	if l := info.HardwareLabel(""); l != `MBP 14" M4 16/512` {
		t.Errorf("default label %q", l)
	}
}

func TestHardwareLabelTemplates(t *testing.T) {
	info := Collect(context.Background(), m4Runner())
	for tmpl, want := range map[string]string{
		`{Family} {size} {year} · {chip} {cores}`: `MacBook Pro 14" 2024 · M4 4P+6E`,
		`{name}`:                 "MacBook Pro (14-inch, Nov 2024)",
		`{family} {chip} {gpu}c`: "MBP M4 10c",
		`{serial} {a} {part}`:    "FAKESERIAL A3112 MW2U3CZ/A",
	} {
		if got := info.HardwareLabel(tmpl); got != want {
			t.Errorf("%s: got %q, want %q", tmpl, got, want)
		}
	}

	// Intel MacBook: no IODeviceTree product node, no GPU count, no disk size.
	intel := Info{Model: "MacBookPro16,1", CPU: "Intel(R) Core(TM) i7-9750H CPU @ 2.60GHz", CPUCores: 12, MemoryGB: 16}
	intel.Hardware = Hardware{Family: familyOf("", intel.Model), Chip: chipOf("", intel.CPU)}
	if l := intel.HardwareLabel(""); l != "MBP i7-9750H 16" {
		t.Errorf("intel label %q (empty tokens must collapse, no dangling slash)", l)
	}
	if s := intel.HardwareSummary(); s != "MacBook Pro · i7-9750H (12 CPU) · 16 GB" {
		t.Errorf("intel summary %q", s)
	}
	if l := (Info{}).HardwareLabel(""); l != "" {
		t.Errorf("unknown host must render empty, got %q", l)
	}
}

func TestValidateHardwareFormat(t *testing.T) {
	if err := ValidateHardwareFormat(DefaultHardwareFormat + " {serial}"); err != nil {
		t.Fatal(err)
	}
	err := ValidateHardwareFormat("{family} {cpu}")
	if err == nil || !strings.Contains(err.Error(), "unknown token {cpu}") || !strings.Contains(err.Error(), "{chip}") {
		t.Fatalf("expected unknown-token error listing alternatives, got %v", err)
	}
}

func TestStorageLabel(t *testing.T) {
	for bytes, want := range map[uint64]string{
		0:                 "",
		121_332_826_112:   "128",
		251_000_190_976:   "256",
		500_277_792_768:   "512",
		1_000_555_581_440: "1T",
		2_001_111_162_880: "2T",
	} {
		if got := StorageLabel(bytes); got != want {
			t.Errorf("%d: got %q, want %q", bytes, got, want)
		}
	}
}

func TestFamilyAndChip(t *testing.T) {
	cases := []struct{ product, model, family string }{
		{"MacBook Air (13-inch, M2, 2022)", "Mac14,2", "MacBook Air"},
		{"Mac mini (2024)", "Mac16,10", "Mac mini"},
		{"", "Macmini9,1", "Mac mini"},
		{"", "MacBookAir10,1", "MacBook Air"},
		{"", "Mac16,1", ""},
	}
	for _, c := range cases {
		if got := familyOf(c.product, c.model); got != c.family {
			t.Errorf("familyOf(%q,%q) = %q, want %q", c.product, c.model, got, c.family)
		}
	}
	if got := chipOf("Apple M1 Max", ""); got != "M1 Max" {
		t.Errorf("chip %q", got)
	}
	if got := chipOf("", "Apple M2 Pro"); got != "M2 Pro" {
		t.Errorf("chip from brand %q", got)
	}
}
