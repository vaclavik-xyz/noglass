package history

import (
	"context"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
)

// Recorder writes one snapshot per local day: at start when today's record
// is missing, then on every tick (hourly) until it exists. Checking often
// instead of sleeping until midnight survives clock changes, sleep and
// restarts without double-recording.
type Recorder struct {
	Path    string
	Inspect func(ctx context.Context) battery.Info
	Now     func() time.Time
	OnError func(error)
}

// RecordIfDue records today's snapshot unless it already exists or the host
// has no battery. It returns whether a record was written.
func (r *Recorder) RecordIfDue(ctx context.Context) (bool, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	t := now()
	recs, err := Load(r.Path)
	if err != nil {
		return false, err
	}
	if HasDate(recs, t.Format(time.DateOnly)) {
		return false, nil
	}
	info := r.Inspect(ctx)
	if !info.Present || info.DesignCapacityMah == 0 {
		return false, nil
	}
	return Append(r.Path, FromInfo(info, t))
}

// Run records immediately and then every interval until ctx is done.
func (r *Recorder) Run(ctx context.Context, interval time.Duration) {
	tick := func() {
		if _, err := r.RecordIfDue(ctx); err != nil && r.OnError != nil {
			r.OnError(err)
		}
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
