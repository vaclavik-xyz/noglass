package history

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
)

var day0 = time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)

func neptunInfo() battery.Info {
	return battery.Info{
		Present: true, Percent: 80, ExternalConnected: true, CycleCount: 206,
		DesignCapacityMah: 6249, MaxCapacityMah: 5560, NominalCapacityMah: 5712, HealthPercent: 89.0,
		TempCelsius: 29.9, DailyMinSoc: 78, DailyMaxSoc: 78, AdapterWatts: 60,
		LifetimeAvgTemperature: 251, LifetimeMaxTemperature: 41, LifetimeOperatingTime: 19558,
	}
}

func TestRecorderOncePerDay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "battery-history.jsonl")
	now := day0
	inspects := 0
	rec := &Recorder{
		Path:    path,
		Now:     func() time.Time { return now },
		Inspect: func(context.Context) battery.Info { inspects++; return neptunInfo() },
	}
	ctx := context.Background()

	if wrote, err := rec.RecordIfDue(ctx); err != nil || !wrote {
		t.Fatalf("first record: wrote=%v err=%v", wrote, err)
	}
	now = day0.Add(10 * time.Hour) // same day, e.g. agent restart
	if wrote, err := rec.RecordIfDue(ctx); err != nil || wrote {
		t.Fatalf("second record same day must be skipped: wrote=%v err=%v", wrote, err)
	}
	if inspects != 1 {
		t.Fatalf("same-day check must not inspect hardware, inspected %d times", inspects)
	}
	now = day0.AddDate(0, 0, 1)
	if wrote, _ := rec.RecordIfDue(ctx); !wrote {
		t.Fatal("next day must record")
	}

	recs, err := Load(path)
	if err != nil || len(recs) != 2 {
		t.Fatalf("expected 2 records, got %d (%v)", len(recs), err)
	}
	r := recs[0]
	if r.Date != "2026-01-01" || r.HealthPercent != 89.0 || r.MaxCapacityMah != 5560 || r.NominalCapacityMah != 5712 ||
		r.DailyMaxSoc != 78 || r.LifetimeOperatingTime != 19558 || r.LifetimeAvgTemperature != 251 || !r.ExternalConnected {
		t.Fatalf("record fields not captured: %+v", r)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("log must be world-readable, mode %v", st.Mode())
	}
}

func TestRecorderSkipsDesktop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	rec := &Recorder{Path: path, Now: func() time.Time { return day0 },
		Inspect: func(context.Context) battery.Info { return battery.Info{} }}
	if wrote, err := rec.RecordIfDue(context.Background()); wrote || err != nil {
		t.Fatalf("desktop Mac must not record: %v %v", wrote, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("no file expected for desktop Mac")
	}
}

func TestAppendSurvivesTornLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	if _, err := Append(path, FromInfo(neptunInfo(), day0)); err != nil {
		t.Fatal(err)
	}
	// Simulate a power cut in the middle of a write.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"v":1,"time":"2026-01-02T09:00:00Z","date":"2026-01-0`)
	f.Close()

	if wrote, err := Append(path, FromInfo(neptunInfo(), day0.AddDate(0, 0, 2))); err != nil || !wrote {
		t.Fatalf("append after torn line: %v %v", wrote, err)
	}
	recs, err := Load(path)
	if err != nil || len(recs) != 2 || recs[1].Date != "2026-01-03" {
		t.Fatalf("torn line must be skipped, new record kept: %+v %v", recs, err)
	}
}

func TestAppendPrunesBeyondRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	old := day0.Add(-Retention - 48*time.Hour)
	Append(path, FromInfo(neptunInfo(), old))
	Append(path, FromInfo(neptunInfo(), day0.AddDate(0, 0, -1)))
	Append(path, FromInfo(neptunInfo(), day0))
	recs, _ := Load(path)
	if len(recs) != 2 || recs[0].Date != "2025-12-31" {
		t.Fatalf("expected record older than retention pruned, got %+v", recs)
	}
}

// series builds one record per day with health and capacity falling linearly.
func series(days int, healthPerDay float64, cyclesPerDay float64) []Record {
	var out []Record
	for i := 0; i < days; i++ {
		info := neptunInfo()
		info.HealthPercent = 95 + healthPerDay*float64(i)
		info.MaxCapacityMah = int(6000 + healthPerDay/100*6249*float64(i))
		info.CycleCount = 100 + int(cyclesPerDay*float64(i))
		out = append(out, FromInfo(info, day0.AddDate(0, 0, i)))
	}
	return out
}

func TestTrendInsufficientData(t *testing.T) {
	tr := ComputeTrend(nil, day0)
	if tr.HealthPer30d != nil || tr.CyclesPerDay != nil || tr.Short() != "no data" {
		t.Fatalf("empty history must not report numbers: %+v", tr)
	}
	for _, w := range tr.Windows {
		if w.OK || w.Reason == "" {
			t.Fatalf("empty window must explain itself: %+v", w)
		}
	}

	tr = trendNow(series(5, -0.1, 0.5))
	if tr.HealthPer30d != nil || tr.Windows[0].OK || !strings.Contains(tr.Windows[0].Reason, "need ≥21 days") {
		t.Fatalf("5 days must not yield a 30-day trend: %+v", tr)
	}
	if tr.CyclesPerDay != nil || !strings.Contains(tr.CyclesReason, "need 7 days") {
		t.Fatalf("5 days must not yield cycles/day: %+v", tr)
	}
	if tr.Short() != "4d data" {
		t.Fatalf("label = %q", tr.Short())
	}

	// Long span but only a handful of records (agent mostly offline).
	sparse := []Record{}
	for i, r := range series(40, -0.02, 1) {
		if i%10 == 0 || i == 39 {
			sparse = append(sparse, r)
		}
	}
	tr = trendNow(sparse)
	if tr.Windows[0].OK || !strings.Contains(tr.Windows[0].Reason, "daily records") {
		t.Fatalf("sparse window must be rejected: %+v", tr.Windows[0])
	}
}

func TestTrendFitsWindows(t *testing.T) {
	// 0.02 pp/day health loss, 0.5 cycles/day, 120 days of data.
	tr := trendNow(series(120, -0.02, 0.5))
	w30, w90 := tr.Windows[0], tr.Windows[1]
	if !w30.OK || !w90.OK {
		t.Fatalf("expected both windows usable: %+v", tr.Windows)
	}
	if w30.HealthDelta != -0.6 || w90.HealthDelta != -1.8 {
		t.Fatalf("health deltas: 30d %.2f, 90d %.2f", w30.HealthDelta, w90.HealthDelta)
	}
	if w90.CapacityDeltaMah > -100 || w90.CapacityDeltaMah < -125 {
		t.Fatalf("90d capacity delta %d mAh, want about -112", w90.CapacityDeltaMah)
	}
	if tr.HealthPer30d == nil || *tr.HealthPer30d != -0.6 || tr.Label != "-0.6%/30d" {
		t.Fatalf("per-30d: %+v label %q", tr.HealthPer30d, tr.Label)
	}
	if tr.CyclesPerDay == nil || *tr.CyclesPerDay < 0.48 || *tr.CyclesPerDay > 0.52 {
		t.Fatalf("cycles/day %v", tr.CyclesPerDay)
	}

	// 40 days: 30-day window usable, 90-day not; per-30d falls back to 30d.
	tr = trendNow(series(40, -0.02, 0.5))
	if !tr.Windows[0].OK || tr.Windows[1].OK || tr.HealthPer30d == nil || *tr.HealthPer30d != -0.6 {
		t.Fatalf("40 days: %+v", tr)
	}
}

func TestTrendIgnoresDataBeforeBatterySwap(t *testing.T) {
	recs := series(60, -0.05, 1)
	for i := 50; i < 60; i++ { // new pack: cycles reset
		recs[i].CycleCount = i - 50
		recs[i].HealthPercent = 100
	}
	tr := trendNow(recs)
	if !tr.BatterySwapped || tr.Records != 10 || tr.HealthPer30d != nil {
		t.Fatalf("expected trend restarted after swap: %+v", tr)
	}
}

func TestParseSince(t *testing.T) {
	now := day0
	for in, want := range map[string]time.Time{
		"90d":        now.AddDate(0, 0, -90),
		"2w":         now.AddDate(0, 0, -14),
		"48h":        now.Add(-48 * time.Hour),
		"2025-06-01": time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC),
	} {
		got, err := ParseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%s: got %v %v", in, got, err)
		}
	}
	if _, err := ParseSince("yesterday", now); err == nil {
		t.Error("expected error")
	}
}

// trendNow evaluates a trend right after its newest record (fresh log).
func trendNow(recs []Record) Trend {
	return ComputeTrend(recs, recs[len(recs)-1].Time.Add(time.Hour))
}

func TestTrendStale(t *testing.T) {
	recs := series(120, -0.02, 0.5)
	last := recs[len(recs)-1].Time

	fresh := ComputeTrend(recs, last.Add(47*time.Hour))
	if fresh.Stale || fresh.Label != "-0.6%/30d" {
		t.Fatalf("a record under 2 days old is current: %+v", fresh)
	}

	stale := ComputeTrend(recs, last.Add(5*24*time.Hour+3*time.Hour))
	if !stale.Stale || stale.AgeDays != 5.1 || stale.Label != "stale 5d" || stale.Short() != "stale 5d" {
		t.Fatalf("expected stale 5d, got stale=%v age=%.1f label=%q", stale.Stale, stale.AgeDays, stale.Label)
	}
	// The fitted numbers stay available for inspection, labelled as of LastDate.
	if stale.HealthPer30d == nil || stale.LastDate != recs[len(recs)-1].Date {
		t.Fatalf("stale trend keeps its history: %+v", stale)
	}

	if tr := ComputeTrend(nil, last.Add(30*24*time.Hour)); tr.Stale || tr.Label != "no data" {
		t.Fatalf("an empty log is 'no data', not stale: %+v", tr)
	}
}

// A same-day record has age 0 and is not stale; both fields must still be
// in the JSON so the API distinguishes "fresh" from "agent too old".
func TestTrendJSONKeepsFreshAgeAndStale(t *testing.T) {
	recs := series(3, -0.02, 0.5)
	b, err := json.Marshal(ComputeTrend(recs, recs[len(recs)-1].Time))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"age_days":0`, `"stale":false`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("trend JSON lacks %s: %s", want, b)
		}
	}
}
