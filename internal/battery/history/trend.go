package history

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Windows the trend is reported for, in days.
var Windows = []int{30, 90}

// A window needs at least this share of its length covered by data and one
// record per minWindowDensity days, otherwise the slope is mostly noise
// (health from AppleRawMaxCapacity jitters by ~±0.5 % day to day).
const (
	minWindowCoverage = 0.7
	minWindowDensity  = 3
	minCycleSpanDays  = 7
)

// WindowTrend is the fitted change over one window. Deltas are signed:
// negative HealthDelta means the battery lost health.
type WindowTrend struct {
	Days             int     `json:"days"`
	OK               bool    `json:"ok"`
	Reason           string  `json:"reason,omitempty"` // why OK is false
	Points           int     `json:"points"`
	SpanDays         float64 `json:"span_days"`
	HealthDelta      float64 `json:"health_delta,omitempty"`       // percentage points over Days
	CapacityDeltaMah int     `json:"capacity_delta_mah,omitempty"` // mAh over Days
}

// Trend summarises how fast a battery ages.
type Trend struct {
	Records      int           `json:"records"`
	FirstDate    string        `json:"first_date,omitempty"`
	LastDate     string        `json:"last_date,omitempty"`
	SpanDays     float64       `json:"span_days"`
	Windows      []WindowTrend `json:"windows"`
	CyclesPerDay *float64      `json:"cycles_per_day,omitempty"`
	CyclesReason string        `json:"cycles_reason,omitempty"`
	// HealthPer30d is the health change normalised to 30 days, taken from
	// the longest usable window (nil while data is insufficient).
	HealthPer30d *float64 `json:"health_per_30d,omitempty"`
	// BatterySwapped is set when cycles or design capacity dropped, i.e. the
	// pack was replaced; the trend then only uses records after the swap.
	BatterySwapped bool      `json:"battery_swapped,omitempty"`
	last           time.Time // newest record used, for the age check
	// AgeDays is how old the latest record was at evaluation time. Stale is
	// set beyond StaleAfter: the agent stopped recording (not running, host
	// off), so the trend describes LastDate, not today. Both are always
	// emitted (no omitempty): a fresh log reports age_days 0 and stale false,
	// which clients must be able to tell from an older agent without them.
	AgeDays float64 `json:"age_days"`
	Stale   bool    `json:"stale"`
	// Label is Short() precomputed for the web dashboard.
	Label string `json:"label"`
}

// StaleAfter is how old the newest record may get before the log counts as
// no longer being written. The recorder writes daily, so two days leave room
// for one missed day (reboot over midnight, a day powered off).
const StaleAfter = 48 * time.Hour

// ComputeTrend fits health and capacity over the 30/90-day windows ending at
// the latest record and flags the result stale when that record is older
// than StaleAfter at now. It never extrapolates: a window without enough data
// is reported as not OK with the reason.
func ComputeTrend(recs []Record, now time.Time) Trend {
	t := computeTrend(recs)
	if t.Records > 0 {
		age := now.Sub(t.last)
		if age < 0 {
			age = 0
		}
		t.AgeDays = round1(days(age.Hours()))
		t.Stale = age > StaleAfter
	}
	t.Label = t.Short()
	return t
}

func computeTrend(recs []Record) Trend {
	recs = append([]Record(nil), recs...)
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].Time.Before(recs[j].Time) })

	var t Trend
	recs, t.BatterySwapped = afterLastSwap(recs)
	t.Records = len(recs)
	if len(recs) == 0 {
		for _, w := range Windows {
			t.Windows = append(t.Windows, WindowTrend{Days: w, Reason: "no history recorded yet"})
		}
		t.CyclesReason = "no history recorded yet"
		return t
	}
	first, last := recs[0], recs[len(recs)-1]
	t.last = last.Time
	t.FirstDate, t.LastDate = first.Date, last.Date
	t.SpanDays = days(last.Time.Sub(first.Time).Hours())

	for _, w := range Windows {
		t.Windows = append(t.Windows, fitWindow(recs, w))
	}
	for i := len(t.Windows) - 1; i >= 0; i-- {
		if wt := t.Windows[i]; wt.OK {
			v := round1(wt.HealthDelta * 30 / float64(wt.Days))
			t.HealthPer30d = &v
			break
		}
	}

	cyc := Since(recs, last.Time.AddDate(0, 0, -90))
	span := days(last.Time.Sub(cyc[0].Time).Hours())
	if span < minCycleSpanDays {
		t.CyclesReason = fmt.Sprintf("need %d days of history, have %.0f", minCycleSpanDays, span)
	} else {
		v := math.Round(float64(last.CycleCount-cyc[0].CycleCount)/span*100) / 100
		t.CyclesPerDay = &v
	}
	return t
}

func fitWindow(recs []Record, w int) WindowTrend {
	last := recs[len(recs)-1]
	in := Since(recs, last.Time.AddDate(0, 0, -w))
	wt := WindowTrend{Days: w, Points: len(in)}
	wt.SpanDays = days(last.Time.Sub(in[0].Time).Hours())
	needSpan := minWindowCoverage * float64(w)
	needPoints := w / minWindowDensity
	switch {
	case wt.SpanDays < needSpan:
		wt.Reason = fmt.Sprintf("need ≥%.0f days of history, have %.0f", needSpan, wt.SpanDays)
		return wt
	case wt.Points < needPoints:
		wt.Reason = fmt.Sprintf("need ≥%d daily records in the window, have %d", needPoints, wt.Points)
		return wt
	}
	xs := make([]float64, len(in))
	hs := make([]float64, len(in))
	cs := make([]float64, len(in))
	for i, r := range in {
		xs[i] = days(r.Time.Sub(in[0].Time).Hours())
		hs[i] = r.HealthPercent
		cs[i] = float64(r.MaxCapacityMah)
	}
	wt.OK = true
	wt.HealthDelta = round1(slope(xs, hs) * float64(w))
	wt.CapacityDeltaMah = int(math.Round(slope(xs, cs) * float64(w)))
	return wt
}

// afterLastSwap drops records from before a battery replacement, detected
// as a drop in cycle count or a change in design capacity.
func afterLastSwap(recs []Record) ([]Record, bool) {
	start := 0
	for i := 1; i < len(recs); i++ {
		p, c := recs[i-1], recs[i]
		if c.CycleCount < p.CycleCount || (p.DesignCapacityMah > 0 && c.DesignCapacityMah > 0 && c.DesignCapacityMah != p.DesignCapacityMah) {
			start = i
		}
	}
	return recs[start:], start > 0
}

// slope is the least-squares slope of ys over xs (units of y per day).
func slope(xs, ys []float64) float64 {
	n := float64(len(xs))
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx += xs[i]
		sy += ys[i]
		sxx += xs[i] * xs[i]
		sxy += xs[i] * ys[i]
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return 0
	}
	return (n*sxy - sx*sy) / den
}

func days(hours float64) float64 { return hours / 24 }

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// Short is a compact label for fleet tables, e.g. "-0.4%/30d", "4d data" or
// "stale 5d" (a stale trend is never shown as if it were current).
func (t Trend) Short() string {
	if t.Stale {
		return fmt.Sprintf("stale %.0fd", math.Floor(t.AgeDays))
	}
	if t.HealthPer30d != nil {
		return fmt.Sprintf("%+.1f%%/30d", *t.HealthPer30d)
	}
	if t.Records == 0 {
		return "no data"
	}
	return fmt.Sprintf("%.0fd data", t.SpanDays)
}
