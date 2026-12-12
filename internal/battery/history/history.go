// Package history keeps a local, append-only daily log of battery telemetry
// so ageing can be measured over months (macOS keeps `pmset -g log` for only
// about a week).
//
// Storage is JSON Lines, one record per local day. JSONL was chosen over
// SQLite because the data is tiny (~400 B/day, under 2 MB per decade), it
// needs no cgo or extra dependency, appends are a single write, a line torn by
// a power cut only costs that line, and an operator can read it with tail/jq.
// Nothing here sends data anywhere.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
)

// DefaultPath is where the root agent keeps the log. It is world-readable so
// `noglass battery history` and `noglass status` work without sudo.
const DefaultPath = "/Library/Application Support/noglass/battery-history.jsonl"

// Retention bounds the log; older records are pruned on append.
const Retention = 10 * 365 * 24 * time.Hour

const schemaVersion = 1

// Record is one daily battery snapshot.
type Record struct {
	V                  int       `json:"v"`
	Time               time.Time `json:"time"`
	Date               string    `json:"date"` // host-local YYYY-MM-DD; one record per date
	HealthPercent      float64   `json:"health_percent"`
	MaxCapacityMah     int       `json:"max_capacity_mah"`
	DesignCapacityMah  int       `json:"design_capacity_mah"`
	NominalCapacityMah int       `json:"nominal_capacity_mah,omitempty"`
	CycleCount         int       `json:"cycle_count"`
	TempCelsius        float64   `json:"temp_celsius,omitempty"`
	Percent            int       `json:"percent"`
	DailyMinSoc        int       `json:"daily_min_soc,omitempty"`
	DailyMaxSoc        int       `json:"daily_max_soc,omitempty"`
	IsCharging         bool      `json:"is_charging"`
	ExternalConnected  bool      `json:"external_connected"`
	AdapterWatts       int       `json:"adapter_watts,omitempty"`
	// Raw LifetimeData values; see battery.Info for the observed units.
	LifetimeAvgTemperature int `json:"lifetime_avg_temperature,omitempty"`
	LifetimeMaxTemperature int `json:"lifetime_max_temperature,omitempty"`
	LifetimeOperatingTime  int `json:"lifetime_operating_time,omitempty"`
}

// FromInfo builds a record for the given instant.
func FromInfo(info battery.Info, now time.Time) Record {
	return Record{
		V:                      schemaVersion,
		Time:                   now.UTC().Truncate(time.Second),
		Date:                   now.Format(time.DateOnly),
		HealthPercent:          info.HealthPercent,
		MaxCapacityMah:         info.MaxCapacityMah,
		DesignCapacityMah:      info.DesignCapacityMah,
		NominalCapacityMah:     info.NominalCapacityMah,
		CycleCount:             info.CycleCount,
		TempCelsius:            info.TempCelsius,
		Percent:                info.Percent,
		DailyMinSoc:            info.DailyMinSoc,
		DailyMaxSoc:            info.DailyMaxSoc,
		IsCharging:             info.IsCharging,
		ExternalConnected:      info.ExternalConnected,
		AdapterWatts:           info.AdapterWatts,
		LifetimeAvgTemperature: info.LifetimeAvgTemperature,
		LifetimeMaxTemperature: info.LifetimeMaxTemperature,
		LifetimeOperatingTime:  info.LifetimeOperatingTime,
	}
}

// Load reads all records, oldest first. A missing file is an empty history;
// unparsable lines (e.g. one torn by a power cut) are skipped.
func Load(path string) ([]Record, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decode(f)
}

func decode(r io.Reader) ([]Record, error) {
	var out []Record
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil || rec.Date == "" {
			continue
		}
		out = append(out, rec)
	}
	return out, sc.Err()
}

// HasDate reports whether a record for the given local date exists.
func HasDate(recs []Record, date string) bool {
	for _, r := range recs {
		if r.Date == date {
			return true
		}
	}
	return false
}

// Append writes rec unless a record for rec.Date already exists (one per
// day). It returns whether a record was written.
func Append(path string, rec Record) (bool, error) {
	if rec.Date == "" {
		return false, errors.New("battery history: record has no date")
	}
	recs, err := Load(path)
	if err != nil {
		return false, err
	}
	if HasDate(recs, rec.Date) {
		return false, nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}

	cutoff := rec.Time.Add(-Retention)
	if len(recs) > 0 && recs[0].Time.Before(cutoff) {
		kept := recs[:0]
		for _, r := range recs {
			if !r.Time.Before(cutoff) {
				kept = append(kept, r)
			}
		}
		return true, rewrite(path, append(kept, rec))
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, err
	}
	defer f.Close()
	// A torn last line (power cut mid-write) must not swallow this record.
	if st, err := f.Stat(); err == nil && st.Size() > 0 && !endsWithNewline(path, st.Size()) {
		line = append([]byte("\n"), line...)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return false, err
	}
	return true, f.Sync()
}

func endsWithNewline(path string, size int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, size-1); err != nil {
		return true
	}
	return b[0] == '\n'
}

func rewrite(path string, recs []Record) error {
	var buf bytes.Buffer
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".battery-history-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Since returns the records at or after t.
func Since(recs []Record, t time.Time) []Record {
	var out []Record
	for _, r := range recs {
		if !r.Time.Before(t) {
			out = append(out, r)
		}
	}
	return out
}

// ParseSince accepts "90d", "12w", a Go duration ("720h") or a date (YYYY-MM-DD).
func ParseSince(s string, now time.Time) (time.Time, error) {
	if t, err := time.ParseInLocation(time.DateOnly, s, now.Location()); err == nil {
		return t, nil
	}
	var n int
	var unit string
	if _, err := fmt.Sscanf(s, "%d%s", &n, &unit); err == nil && n > 0 {
		switch unit {
		case "d":
			return now.AddDate(0, 0, -n), nil
		case "w":
			return now.AddDate(0, 0, -7*n), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q (use 90d, 12w, 720h or YYYY-MM-DD)", s)
}
