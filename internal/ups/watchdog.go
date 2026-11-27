package ups

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Mode describes the current UPS power state of a MacBook node.
type Mode string

const (
	ModeDisabled     Mode = "disabled"
	ModeDesktop      Mode = "desktop"
	ModeOnAC         Mode = "on_ac"
	ModeOnBattery    Mode = "on_battery"
	ModeLowBattery   Mode = "low_battery"
	ModeShuttingDown Mode = "shutting_down"
)

// Event represents an emitted UPS state transition.
type Event struct {
	Time        time.Time `json:"time"`
	Hostname    string    `json:"hostname"`
	Type        string    `json:"type"` // power_lost, low_battery, shutdown_triggered, power_restored
	Mode        Mode      `json:"mode"`
	BatteryPct  int       `json:"battery_pct"`
	PowerSource string    `json:"power_source"`
	Message     string    `json:"message"`
}

// Status exposes the watchdog's live state for the agent API & dashboard.
type Status struct {
	Enabled           bool      `json:"enabled"`
	Mode              Mode      `json:"mode"`
	WarnAtPercent     int       `json:"warn_at_percent,omitempty"`
	ShutdownAtPercent int       `json:"shutdown_at_percent,omitempty"`
	LastCheck         time.Time `json:"last_check,omitempty"`
	LastEvent         *Event    `json:"last_event,omitempty"`
	RecentEvents      []Event   `json:"recent_events,omitempty"`
}

// Watchdog monitors MacBook AC/battery state, emits webhook alerts, and performs
// graceful shutdown before the internal battery dies.
type Watchdog struct {
	cfg      config.UPSConfig
	hostname string
	runner   execx.Runner
	logger   *slog.Logger
	client   *http.Client

	mu           sync.RWMutex
	mode         Mode
	lastCheck    time.Time
	recentEvents []Event
	onEvent      func(Event)
	preShutdown  func(context.Context)
	hookRan      bool
}

// New creates a new Smart UPS watchdog.
func New(cfg config.UPSConfig, hostname string, r execx.Runner, logger *slog.Logger) *Watchdog {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.WarnAtPercent == 0 {
		cfg.WarnAtPercent = 30
	}
	if cfg.ShutdownAtPercent == 0 {
		cfg.ShutdownAtPercent = 15
	}
	initial := ModeDisabled
	if cfg.Enabled {
		initial = ModeOnAC
	}
	return &Watchdog{
		cfg:      cfg,
		hostname: hostname,
		runner:   r,
		logger:   logger,
		client:   &http.Client{Timeout: 4 * time.Second},
		mode:     initial,
	}
}

// SetEventCallback registers a listener (e.g., SSE broadcaster) for UPS transitions.
func (w *Watchdog) SetEventCallback(fn func(Event)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onEvent = fn
}

// SetPreShutdownHook registers a cleanup function (e.g., gracefully stopping Tart VMs)
// that runs with a strict 60s timeout immediately before UPS host shutdown.
func (w *Watchdog) SetPreShutdownHook(fn func(context.Context)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.preShutdown = fn
}

// Status returns a thread-safe snapshot of the watchdog state.
func (w *Watchdog) Status() Status {
	w.mu.RLock()
	defer w.mu.RUnlock()

	st := Status{
		Enabled:           w.cfg.Enabled,
		Mode:              w.mode,
		WarnAtPercent:     w.cfg.WarnAtPercent,
		ShutdownAtPercent: w.cfg.ShutdownAtPercent,
		LastCheck:         w.lastCheck,
	}
	if len(w.recentEvents) > 0 {
		ev := w.recentEvents[len(w.recentEvents)-1]
		st.LastEvent = &ev
		st.RecentEvents = append([]Event(nil), w.recentEvents...)
	}
	return st
}

// Run polls battery status on the given interval until ctx is cancelled.
func (w *Watchdog) Run(ctx context.Context, interval time.Duration) {
	if !w.cfg.Enabled {
		return
	}
	if interval <= 0 {
		interval = 15 * time.Second
	}

	w.Evaluate(ctx, battery.Inspect(ctx, w.runner))

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.Evaluate(ctx, battery.Inspect(ctx, w.runner))
		}
	}
}

// Evaluate processes one battery reading, transitions state, sends webhooks, and
// triggers (and retries) graceful shutdown if battery drops below the shutdown threshold.
func (w *Watchdog) Evaluate(ctx context.Context, b battery.Info) *Event {
	w.mu.Lock()
	w.lastCheck = time.Now().UTC()
	if !w.cfg.Enabled {
		w.mode = ModeDisabled
		w.mu.Unlock()
		return nil
	}
	if !b.Present {
		w.mode = ModeDesktop
		w.mu.Unlock()
		return nil
	}

	prev := w.mode
	// Require pmset to report AC Power AND battery not actively discharging (handles weak charger / batt adapter-off).
	// If PowerSource is empty (pmset failed), do NOT assume AC power.
	discharging := b.AmperageA < -0.05
	onAC := b.PowerSource == "AC Power" && !discharging
	var emitted *Event
	shouldShutdown := false

	switch {
	case onAC:
		w.mode = ModeOnAC
		w.hookRan = false
		if prev == ModeOnBattery || prev == ModeLowBattery || prev == ModeShuttingDown {
			ev := Event{
				Time:        w.lastCheck,
				Hostname:    w.hostname,
				Type:        "power_restored",
				Mode:        ModeOnAC,
				BatteryPct:  b.Percent,
				PowerSource: b.PowerSource,
				Message:     fmt.Sprintf("[%s] AC power restored (battery at %d%%)", w.hostname, b.Percent),
			}
			emitted = &ev
		}

	case b.Percent > 0 && b.Percent <= w.cfg.ShutdownAtPercent:
		w.mode = ModeShuttingDown
		shouldShutdown = true
		if prev != ModeShuttingDown {
			ev := Event{
				Time:        w.lastCheck,
				Hostname:    w.hostname,
				Type:        "shutdown_triggered",
				Mode:        ModeShuttingDown,
				BatteryPct:  b.Percent,
				PowerSource: b.PowerSource,
				Message:     fmt.Sprintf("[%s] CRITICAL: battery at %d%% (<= %d%%) on battery/discharging — triggering graceful shutdown", w.hostname, b.Percent, w.cfg.ShutdownAtPercent),
			}
			emitted = &ev
		}

	case b.Percent > 0 && b.Percent <= w.cfg.WarnAtPercent:
		w.mode = ModeLowBattery
		if prev != ModeLowBattery && prev != ModeShuttingDown {
			ev := Event{
				Time:        w.lastCheck,
				Hostname:    w.hostname,
				Type:        "low_battery",
				Mode:        ModeLowBattery,
				BatteryPct:  b.Percent,
				PowerSource: b.PowerSource,
				Message:     fmt.Sprintf("[%s] WARNING: discharging on battery at %d%% (shutdown threshold %d%%)", w.hostname, b.Percent, w.cfg.ShutdownAtPercent),
			}
			emitted = &ev
		}

	default:
		w.mode = ModeOnBattery
		if prev != ModeOnBattery && prev != ModeLowBattery && prev != ModeShuttingDown {
			ev := Event{
				Time:        w.lastCheck,
				Hostname:    w.hostname,
				Type:        "power_lost",
				Mode:        ModeOnBattery,
				BatteryPct:  b.Percent,
				PowerSource: b.PowerSource,
				Message:     fmt.Sprintf("[%s] AC power lost — running on internal MacBook UPS (%d%%)", w.hostname, b.Percent),
			}
			emitted = &ev
		}
	}

	var (
		cb          func(Event)
		preShutdown func(context.Context)
		runHookNow  bool
	)
	if emitted != nil {
		w.recentEvents = append(w.recentEvents, *emitted)
		if len(w.recentEvents) > 20 {
			w.recentEvents = w.recentEvents[len(w.recentEvents)-20:]
		}
		cb = w.onEvent
	}
	if shouldShutdown && !w.hookRan {
		w.hookRan = true
		runHookNow = true
		preShutdown = w.preShutdown
	}
	w.mu.Unlock()

	if emitted != nil {
		w.logger.Warn("ups transition", "type", emitted.Type, "battery_pct", emitted.BatteryPct, "msg", emitted.Message)
		if cb != nil {
			cb(*emitted)
		}
		if w.cfg.WebhookURL != "" {
			if emitted.Type == "shutdown_triggered" {
				// Send critical shutdown alert synchronously (4s client timeout) before halting host.
				w.sendWebhook(ctx, *emitted)
			} else {
				go w.sendWebhook(context.Background(), *emitted)
			}
		}
	}

	if shouldShutdown {
		if runHookNow && preShutdown != nil {
			w.logger.Info("running UPS pre-shutdown hook (60s timeout)")
			hookCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			preShutdown(hookCtx)
			cancel()
		}
		if _, err := w.runner.Mutate(ctx, "UPS low-battery graceful shutdown", "shutdown", "-h", "now"); err != nil {
			w.logger.Error("UPS shutdown failed (will retry on next poll)", "err", err)
		}
	}

	return emitted
}

func (w *Watchdog) sendWebhook(ctx context.Context, ev Event) {
	payload := map[string]any{
		"content":     ev.Message,
		"event":       ev.Type,
		"hostname":    ev.Hostname,
		"mode":        ev.Mode,
		"battery_pct": ev.BatteryPct,
		"timestamp":   ev.Time.Format(time.RFC3339),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "noglass-ups")
	resp, err := w.client.Do(req)
	if err != nil {
		w.logger.Error("ups webhook failed", "err", err)
		return
	}
	_ = resp.Body.Close()
}
