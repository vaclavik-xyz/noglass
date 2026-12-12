package battery

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// fakeRunner replays canned command output and files for battery inspection.
type fakeRunner struct {
	out     map[string]string // "name arg1 arg2" -> stdout
	files   map[string][]byte
	bins    map[string]string // LookPath name -> path
	dryRun  bool
	mutates []string
	onMut   func(cmd string)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (execx.CmdResult, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	if o, ok := f.out[key]; ok {
		return execx.CmdResult{Stdout: o}, nil
	}
	return execx.CmdResult{ExitCode: 1}, errors.New("not found: " + key)
}
func (f *fakeRunner) Mutate(_ context.Context, _ string, name string, args ...string) (execx.CmdResult, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	f.mutates = append(f.mutates, cmd)
	if f.onMut != nil && !f.dryRun {
		f.onMut(cmd)
	}
	return execx.CmdResult{}, nil
}
func (f *fakeRunner) MutateInteractive(context.Context, string, string, ...string) error { return nil }
func (f *fakeRunner) WriteFile(string, []byte, fs.FileMode) error                        { return nil }
func (f *fakeRunner) WriteFileOwned(string, []byte, fs.FileMode, fs.FileMode, int, int) error {
	return nil
}
func (f *fakeRunner) ReadFile(p string) ([]byte, error) {
	if b, ok := f.files[p]; ok {
		return b, nil
	}
	return nil, fs.ErrNotExist
}
func (f *fakeRunner) Stat(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
func (f *fakeRunner) LookPath(n string) (string, error) {
	if p, ok := f.bins[n]; ok {
		return p, nil
	}
	return "", fs.ErrNotExist
}
func (f *fakeRunner) IsRoot() bool      { return true }
func (f *fakeRunner) DryRun() bool      { return f.dryRun }
func (f *fakeRunner) Actions() []string { return f.mutates }

// Captured on neptun (MacBook Pro M4, macOS 26.7.3) holding at the macOS
// built-in 80% Charge Limit; trimmed to the keys noglass reads.
const neptunPMSet = `Now drawing from 'AC Power'
 -InternalBattery-0 (id=7077987)	80%; AC attached; not charging present: true
`

const neptunIOReg = `+-o AppleSmartBattery  <class AppleSmartBattery>
    {
      "CurrentCapacity" = 80
      "ExternalConnected" = Yes
      "IsCharging" = No
      "MaxCapacity" = 100
      "DesignCapacity" = 6249
      "AppleRawMaxCapacity" = 5560
      "CycleCount" = 206
      "Temperature" = 2985
      "Voltage" = 12298
      "NominalChargeCapacity" = 5712
      "BatteryData" = {"DailyMinSoc"=78,"PassedCharge"=0,"DailyMaxSoc"=78,"StateOfCharge"=78,"Qmax"=(6316,6326,6300),"LifetimeData"={"Raw"=<03ea50>,"UpdateTime"=1797036293,"TemperatureSamples"=312936,"TotalOperatingTime"=19558,"AverageTemperature"=251,"MinimumTemperature"=10,"MaximumTemperature"=41},"CycleCount"=206}
    }
`

const neptunBootSession = "7B41E730-089E-48E6-8109-154B80F1567B"

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func neptunRunner(t *testing.T, bootSession string) *fakeRunner {
	return &fakeRunner{
		out: map[string]string{
			"pmset -g batt":                  neptunPMSet,
			"ioreg -rn AppleSmartBattery":    neptunIOReg,
			"sysctl -n kern.bootsessionuuid": bootSession + "\n",
		},
		files: map[string][]byte{PowerdChargingPlist: readFixture(t, "powerd-charging-manual80.plist")},
	}
}

func TestParsePowerdChargingPlist(t *testing.T) {
	cases := []struct {
		file       string
		wantOK     bool
		wantPct    int
		wantReason string
	}{
		{"powerd-charging-manual80.plist", true, 80, ReasonManualChargeLimit},
		{"powerd-charging-multi.plist", true, 75, ReasonManualChargeLimit}, // strictest active policy wins
		{"powerd-charging-terminated.plist", false, 0, ""},
		{"powerd-charging-empty.plist", false, 0, ""},
	}
	for _, c := range cases {
		pol, ok, err := ParsePowerdChargingPlist(readFixture(t, c.file))
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if ok != c.wantOK || pol.LimitPct != c.wantPct || pol.Reason != c.wantReason {
			t.Fatalf("%s: got ok=%v %+v, want ok=%v pct=%d reason=%q", c.file, ok, pol, c.wantOK, c.wantPct, c.wantReason)
		}
	}
	pol, _, _ := ParsePowerdChargingPlist(readFixture(t, "powerd-charging-manual80.plist"))
	if pol.BootSession != neptunBootSession {
		t.Fatalf("boot session = %q", pol.BootSession)
	}

	for _, junk := range [][]byte{nil, []byte("bplist00"), []byte("<?xml version=\"1.0\"?><plist/>")} {
		if _, ok, err := ParsePowerdChargingPlist(junk); err == nil || ok {
			t.Fatalf("expected error for %q", junk)
		}
	}
	// Truncation must error, never panic.
	full := readFixture(t, "powerd-charging-manual80.plist")
	for n := 0; n < len(full); n += 7 {
		_, _, _ = ParsePowerdChargingPlist(full[:n])
	}
}

func TestInspectNeptunMacOSChargeLimit(t *testing.T) {
	info := Inspect(context.Background(), neptunRunner(t, neptunBootSession))
	if !info.Present || info.Percent != 80 || !info.ExternalConnected || info.IsCharging {
		t.Fatalf("unexpected telemetry: %+v", info)
	}
	if info.DailyMinSoc != 78 || info.DailyMaxSoc != 78 || info.CycleCount != 206 {
		t.Fatalf("BatteryData daily SoC / nested keys: %+v", info)
	}
	if info.NominalCapacityMah != 5712 || info.LifetimeAvgTemperature != 251 || info.LifetimeMaxTemperature != 41 || info.LifetimeOperatingTime != 19558 {
		t.Fatalf("NominalChargeCapacity / LifetimeData: %+v", info)
	}
	if info.ChargeLimitPct != 0 || info.LimiterBackend != "" {
		t.Fatalf("batt is not installed, got %+v", info)
	}
	lim := info.EffectiveLimit()
	if lim.Source != SourceMacOSChargeLimit || lim.Pct != 80 {
		t.Fatalf("expected macOS Charge Limit 80%%, got %+v", lim)
	}
}

func TestInspectIgnoresPolicyFromPreviousBoot(t *testing.T) {
	info := Inspect(context.Background(), neptunRunner(t, "11111111-2222-3333-4444-555555555555"))
	if info.OSChargeLimitPct != 0 {
		t.Fatalf("stale policy must be ignored, got %d%%", info.OSChargeLimitPct)
	}
	// Telemetry still shows the battery parked below full on AC.
	if lim := info.EffectiveLimit(); lim.Source != SourceObserved || lim.Pct != 80 {
		t.Fatalf("expected observed hold at 80%%, got %+v", lim)
	}
}

func TestInspectBattLimit(t *testing.T) {
	r := neptunRunner(t, neptunBootSession)
	r.bins = map[string]string{"batt": "/opt/homebrew/bin/batt"}
	r.out["/opt/homebrew/bin/batt status"] = "Upper limit: 70%\nLower limit: 68%\n"
	info := Inspect(context.Background(), r)
	if lim := info.EffectiveLimit(); lim.Source != SourceNoglass || lim.Pct != 70 {
		t.Fatalf("batt cap must win over the macOS limit, got %+v", lim)
	}

	// batt reports 100% when limiting is disabled: that is no cap.
	r.out["/opt/homebrew/bin/batt status"] = "Upper limit: 100%\n"
	info = Inspect(context.Background(), r)
	if info.ChargeLimitPct != 0 {
		t.Fatalf("batt at 100%% is not a limit, got %+v", info)
	}
}

func TestEffectiveLimitStates(t *testing.T) {
	cases := []struct {
		name string
		info Info
		want LimitSource
		pct  int
	}{
		{"batt", Info{ChargeLimitPct: 65, LimiterBackend: "batt"}, SourceNoglass, 65},
		{"macos manual", Info{OSChargeLimitPct: 85, OSChargeLimitReason: ReasonManualChargeLimit}, SourceMacOSChargeLimit, 85},
		{"macos other policy", Info{OSChargeLimitPct: 80, OSChargeLimitReason: "optimizedBatteryCharging"}, SourceMacOSPolicy, 80},
		{"observed hold", Info{ExternalConnected: true, Percent: 79, DailyMinSoc: 77, DailyMaxSoc: 78}, SourceObserved, 79},
		{"full on AC", Info{ExternalConnected: true, Percent: 100, DailyMaxSoc: 98}, SourceNone, 0},
		{"charging up", Info{ExternalConnected: true, IsCharging: true, Percent: 60}, SourceNone, 0},
		{"on battery", Info{Percent: 60}, SourceNone, 0},
		{"held now but hit 100 today", Info{ExternalConnected: true, Percent: 90, DailyMaxSoc: 99}, SourceNone, 0},
	}
	for _, c := range cases {
		got := c.info.EffectiveLimit()
		if got.Source != c.want || got.Pct != c.pct {
			t.Errorf("%s: got %+v, want %s %d", c.name, got, c.want, c.pct)
		}
	}
}

func TestApplyLimitWithoutBackendFails(t *testing.T) {
	for _, dry := range []bool{false, true} {
		r := neptunRunner(t, neptunBootSession)
		r.dryRun = dry
		msg, err := ApplyLimit(context.Background(), r, 70)
		if !errors.Is(err, ErrNoController) {
			t.Fatalf("dry=%v: expected ErrNoController, got msg=%q err=%v", dry, msg, err)
		}
		if !strings.Contains(err.Error(), "70% NOT applied") {
			t.Fatalf("error must name the unapplied limit: %v", err)
		}
	}
}

func TestApplyLimitVerifiesReadBack(t *testing.T) {
	r := neptunRunner(t, neptunBootSession)
	r.bins = map[string]string{"batt": "/opt/homebrew/bin/batt"}
	r.out["/opt/homebrew/bin/batt status"] = "Upper limit: 100%\n"

	// batt exits 0 but the daemon never applied it.
	if _, err := ApplyLimit(context.Background(), r, 70); err == nil || !strings.Contains(err.Error(), "reports 100%") {
		t.Fatalf("expected read-back mismatch error, got %v", err)
	}

	r.onMut = func(cmd string) {
		if cmd == "/opt/homebrew/bin/batt limit 70" {
			r.out["/opt/homebrew/bin/batt status"] = "Upper limit: 70%\n"
		}
	}
	msg, err := ApplyLimit(context.Background(), r, 70)
	if err != nil || !strings.Contains(msg, "70% via batt (verified)") {
		t.Fatalf("got msg=%q err=%v", msg, err)
	}
}

func TestEffectiveLimitInJSON(t *testing.T) {
	cases := []struct {
		info  Info
		src   LimitSource
		label string
	}{
		{Info{Present: true, ChargeLimitPct: 70, LimiterBackend: "batt"}, SourceNoglass, "cap 70%"},
		{Info{Present: true, OSChargeLimitPct: 80, OSChargeLimitReason: ReasonManualChargeLimit}, SourceMacOSChargeLimit, "cap 80% macOS"},
		{Info{Present: true, OSChargeLimitPct: 80, OSChargeLimitReason: "optimizedBatteryCharging"}, SourceMacOSPolicy, "held 80% macOS"},
		{Info{Present: true, ExternalConnected: true, Percent: 79, DailyMaxSoc: 78}, SourceObserved, "held 79%"},
		{Info{Present: true, ExternalConnected: true, Percent: 100}, SourceNone, "no cap"},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.info)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Percent        int         `json:"percent"`
			EffectiveLimit LimitStatus `json:"effective_limit"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if out.EffectiveLimit.Source != c.src || out.EffectiveLimit.Label != c.label || out.Percent != c.info.Percent {
			t.Errorf("%s: JSON effective_limit = %+v (raw %s)", c.label, out.EffectiveLimit, b)
		}
		// Round-trip: consumers decode Info and re-derive the same answer.
		var back Info
		if err := json.Unmarshal(b, &back); err != nil || back.EffectiveLimit() != c.info.EffectiveLimit() {
			t.Errorf("%s: round-trip mismatch: %+v vs %+v (%v)", c.label, back.EffectiveLimit(), c.info.EffectiveLimit(), err)
		}
	}
}
