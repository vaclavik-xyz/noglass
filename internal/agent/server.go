package agent

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/display"
	"github.com/vaclavik-xyz/noglass/internal/doctor"
	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/power"
	"github.com/vaclavik-xyz/noglass/internal/sysinfo"
	"github.com/vaclavik-xyz/noglass/internal/system"
	"github.com/vaclavik-xyz/noglass/internal/tailscale"
	"github.com/vaclavik-xyz/noglass/internal/tart"
	"github.com/vaclavik-xyz/noglass/internal/ups"
)

const (
	DefaultPort    = 9742
	AgentLabel     = "io.noglass.agent"
	AgentPlistPath = "/Library/LaunchDaemons/io.noglass.agent.plist"
	maxBodyBytes   = 64 << 10
)

// Options configures the persistent noglass node agent.
type Options struct {
	ListenAddr          string // e.g. ":9742" or "100.x.y.z:9742"
	Token               string // Required bearer token for mutating POST actions (unless AllowInsecureNoAuth)
	AllowInsecureNoAuth bool   // Explicit opt-in to run mutating actions without bearer token (dev only)
	AllowNonTailnet     bool   // Allow requests outside loopback/local Tailscale IPs (dev only)
	Version             string
	PollInterval        time.Duration
	UPSConfig           config.UPSConfig
	GUISocketPath       string
	MaxMacOSVMs         int
	ChargeLimitTarget   int    // profile battery.charge_limit doctor compares against (0 = none)
	BatteryHistoryPath  string // daily battery log (default history.DefaultPath)
}

// NodeSnapshot is the canonical telemetry payload returned by GET /api/v1/status.
type NodeSnapshot struct {
	Version   string               `json:"version"`
	Timestamp time.Time            `json:"timestamp"`
	Host      sysinfo.Info         `json:"host"`
	Power     power.State          `json:"power"`
	Battery   battery.Info         `json:"battery"`
	Tailscale tailscale.Status     `json:"tailscale"`
	System    system.State         `json:"system"`
	UPS       ups.Status           `json:"ups"`
	Display   display.HelperStatus `json:"display"`
	Tart      tart.Status          `json:"tart"`
	// BatteryTrend summarises the daily battery log (MacBooks only).
	BatteryTrend *history.Trend `json:"battery_trend,omitempty"`
}

// Server hosts the noglass node HTTP+SSE control API and Smart UPS watchdog.
type Server struct {
	opts          Options
	runner        execx.Runner
	logger        *slog.Logger
	watchdog      *ups.Watchdog
	displayClient *display.Client

	// baseCtx is the context collections run on (Run's ctx; Background
	// until Run). Never a request context, see swrCache.
	baseCtx  context.Context
	snapshot swrCache[NodeSnapshot]
	doc      swrCache[doctor.Report]

	selfIPsMu sync.Mutex
	selfIPs   map[string]bool
	selfIPsAt time.Time

	sseMu   sync.Mutex
	clients map[chan []byte]struct{}
}

// GenerateToken returns a cryptographically random 32-byte hex bearer token.
func GenerateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// NewServer constructs an agent Server. Returns an error if Token is empty and AllowInsecureNoAuth is false.
func NewServer(opts Options, r execx.Runner, logger *slog.Logger) (*Server, error) {
	if opts.Token == "" && !opts.AllowInsecureNoAuth {
		return nil, fmt.Errorf("agent requires a bearer token (--token or NOGLASS_AGENT_TOKEN); pass --insecure-no-auth only for local dev")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if opts.ListenAddr == "" {
		opts.ListenAddr = fmt.Sprintf(":%d", DefaultPort)
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 15 * time.Second
	}
	if opts.BatteryHistoryPath == "" {
		opts.BatteryHistoryPath = history.DefaultPath
	}
	if opts.GUISocketPath == "" {
		opts.GUISocketPath = display.DefaultSocketPath
	}
	if opts.MaxMacOSVMs <= 0 {
		opts.MaxMacOSVMs = tart.AppleEULAMaxMacOSVMs
	}

	host := sysinfo.Collect(context.Background(), r)
	wd := ups.New(opts.UPSConfig, host.Hostname, r, logger)
	wd.SetPreShutdownHook(func(ctx context.Context) {
		if stopped := tart.StopAllRunning(ctx, r); len(stopped) > 0 {
			logger.Info("stopped Tart VMs before UPS shutdown", "vms", stopped)
		}
	})

	s := &Server{
		opts:          opts,
		runner:        r,
		logger:        logger,
		watchdog:      wd,
		displayClient: display.NewClient(opts.GUISocketPath),
		baseCtx:       context.Background(),
		clients:       map[chan []byte]struct{}{},
	}

	wd.SetEventCallback(func(ev ups.Event) {
		s.broadcastSSE("ups", ev)
	})
	return s, nil
}

// Handler builds the HTTP router wrapped in tailnet/loopback + CSRF/Origin guards.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /api/v1/status", s.handleStatus)
	mux.HandleFunc("GET /api/v1/doctor", s.handleDoctor)
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/battery/history", s.handleBatteryHistory)
	mux.HandleFunc("POST /api/v1/actions/battery-limit", s.requireActionAuth(s.handleBatteryLimit))
	mux.HandleFunc("POST /api/v1/actions/reboot", s.requireActionAuth(s.handleReboot))
	mux.HandleFunc("POST /api/v1/actions/display", s.requireActionAuth(s.handleDisplay))
	mux.HandleFunc("POST /api/v1/actions/tart", s.requireActionAuth(s.handleTart))

	return s.securityMiddleware(mux)
}

// Run starts the Smart UPS watchdog and HTTP server until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	s.baseCtx = ctx
	// Warm both caches so the first fleet poll after a (re)start does not
	// wait for a full collection.
	s.snapshot.refresh(ctx, collectTimeout, s.collectSnapshot)
	s.doc.refresh(ctx, collectTimeout, s.collectDoctor)
	go s.watchdog.Run(ctx, s.opts.PollInterval)
	go s.statusBroadcastLoop(ctx)
	if !s.runner.DryRun() {
		rec := &history.Recorder{
			Path:    s.opts.BatteryHistoryPath,
			Inspect: func(ctx context.Context) battery.Info { return battery.Inspect(ctx, s.runner) },
			OnError: func(err error) { s.logger.Warn("battery history", "err", err) },
		}
		go rec.Run(ctx, time.Hour)
	}

	srv := &http.Server{
		Addr:              s.opts.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("noglass agent listening", "addr", s.opts.ListenAddr, "ups_enabled", s.opts.UPSConfig.Enabled, "auth_enabled", s.opts.Token != "")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

// collectTimeout bounds one snapshot or doctor collection. It only guards
// against a hung command; normal collections take a few seconds.
const collectTimeout = time.Minute

// collectSnapshotCached returns the status snapshot, at most maxAge old when
// one is ready, else the last complete one while a refresh runs. ok is false
// only before the first collection has finished.
func (s *Server) collectSnapshotCached(ctx context.Context, maxAge time.Duration) (NodeSnapshot, bool) {
	return s.snapshot.get(ctx, s.baseCtx, maxAge, collectTimeout, s.collectSnapshot)
}

func (s *Server) collectSnapshot(ctx context.Context) NodeSnapshot {
	pwr, _ := power.Inspect(ctx, s.runner)
	dispSt, _ := s.displayClient.Status(ctx)
	snap := NodeSnapshot{
		Version:   s.opts.Version,
		Timestamp: time.Now().UTC(),
		Host:      sysinfo.Collect(ctx, s.runner),
		Power:     pwr,
		Battery:   battery.Inspect(ctx, s.runner),
		Tailscale: tailscale.Inspect(ctx, s.runner),
		System:    system.Inspect(ctx, s.runner),
		UPS:       s.watchdog.Status(),
		Display:   dispSt,
		Tart:      tart.Inspect(ctx, s.runner),
	}
	if snap.Battery.Present {
		if recs, err := history.Load(s.opts.BatteryHistoryPath); err == nil {
			tr := history.ComputeTrend(recs, time.Now())
			snap.BatteryTrend = &tr
		}
	}
	return snap
}

func (s *Server) collectDoctorCached(ctx context.Context, maxAge time.Duration) (doctor.Report, bool) {
	return s.doc.get(ctx, s.baseCtx, maxAge, collectTimeout, s.collectDoctor)
}

func (s *Server) collectDoctor(ctx context.Context) doctor.Report {
	return doctor.Run(ctx, s.runner, doctor.Options{ChargeLimitTarget: s.opts.ChargeLimitTarget})
}

func (s *Server) isAllowedLocalAddr(ctx context.Context, localAddr net.Addr) bool {
	if localAddr == nil {
		return true // httptest.NewRequest has no LocalAddrContextKey
	}
	tcpAddr, ok := localAddr.(*net.TCPAddr)
	if !ok {
		return true
	}
	ipStr := tcpAddr.IP.String()
	if addr, err := netip.ParseAddr(ipStr); err == nil && addr.IsLoopback() {
		return true
	}
	s.selfIPsMu.Lock()
	if s.selfIPs == nil || time.Since(s.selfIPsAt) > 30*time.Second {
		ts := tailscale.Inspect(ctx, s.runner)
		m := map[string]bool{}
		for _, ip := range ts.TailscaleIPs {
			m[ip] = true
		}
		s.selfIPs = m
		s.selfIPsAt = time.Now()
	}
	allowed := s.selfIPs[ipStr]
	s.selfIPsMu.Unlock()
	return allowed
}

func (s *Server) securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject browser-originated cross-origin / CSRF requests outright (agent is API-only).
		if r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden: browser Origin header rejected by noglass agent", http.StatusForbidden)
			return
		}

		if !s.opts.AllowNonTailnet {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			if !tailscale.IsTailscaleOrLoopback(host) {
				http.Error(w, "forbidden: noglass agent only accepts Tailscale or loopback traffic", http.StatusForbidden)
				return
			}
			if localAddr, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr); localAddr != nil {
				if !s.isAllowedLocalAddr(r.Context(), localAddr) {
					http.Error(w, "forbidden: connection arrived on non-Tailscale interface", http.StatusForbidden)
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireActionAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Require application/json Content-Type on POST (prevents text/plain no-cors CSRF).
		ct := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			http.Error(w, "unsupported media type: Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}

		if s.opts.Token != "" {
			auth := r.Header.Get("Authorization")
			const prefix = "Bearer "
			if !strings.HasPrefix(auth, prefix) {
				http.Error(w, "unauthorized: missing Bearer token", http.StatusUnauthorized)
				return
			}
			provided := auth[len(prefix):]
			if subtle.ConstantTimeCompare([]byte(provided), []byte(s.opts.Token)) != 1 {
				http.Error(w, "unauthorized: invalid bearer token", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// Reject trailing garbage
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON content")
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": s.opts.Version,
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.collectSnapshotCached(r.Context(), 5*time.Second)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "status not collected yet"})
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	rep, ok := s.collectDoctorCached(r.Context(), 10*time.Second)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "doctor not collected yet"})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan []byte, 8)
	s.sseMu.Lock()
	s.clients[ch] = struct{}{}
	s.sseMu.Unlock()
	defer func() {
		s.sseMu.Lock()
		delete(s.clients, ch)
		s.sseMu.Unlock()
	}()

	if snap, ok := s.collectSnapshotCached(r.Context(), 5*time.Second); ok {
		if b, err := formatSSE("status", snap); err == nil {
			_, _ = w.Write(b)
			flusher.Flush()
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			if _, err := w.Write(msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) statusBroadcastLoop(ctx context.Context) {
	ticker := time.NewTicker(s.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sseMu.Lock()
			hasClients := len(s.clients) > 0
			s.sseMu.Unlock()
			if hasClients {
				if snap, ok := s.collectSnapshotCached(ctx, 2*time.Second); ok {
					s.broadcastSSE("status", snap)
				}
			}
		}
	}
}

func (s *Server) broadcastSSE(event string, payload any) {
	msg, err := formatSSE(event, payload)
	if err != nil {
		return
	}
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

func formatSSE(event string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, data)), nil
}

// handleBatteryHistory returns the daily battery log and its trend.
// Optional ?since= accepts 90d, 12w, 720h or YYYY-MM-DD.
func (s *Server) handleBatteryHistory(w http.ResponseWriter, r *http.Request) {
	recs, err := history.Load(s.opts.BatteryHistoryPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	trend := history.ComputeTrend(recs, time.Now())
	if q := r.URL.Query().Get("since"); q != "" {
		t, err := history.ParseSince(q, time.Now())
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		recs = history.Since(recs, t)
	}
	if recs == nil {
		recs = []history.Record{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": recs, "trend": trend})
}

func (s *Server) handleBatteryLimit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Limit int `json:"limit"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Limit < 20 || body.Limit > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be between 20 and 100"})
		return
	}
	msg, err := battery.ApplyLimit(r.Context(), s.runner, body.Limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.invalidateCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "limit": body.Limit})
}

func (s *Server) handleReboot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AuthRestart bool `json:"auth_restart"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	if body.AuthRestart {
		// Non-interactive `fdesetup authrestart` in a LaunchDaemon cannot prompt for a password.
		// Verify whether FileVault is active and inform the caller honestly rather than failing silently.
		if res, err := s.runner.Run(r.Context(), "fdesetup", "status"); err == nil {
			if fv := sysinfo.ParseFileVault(res.Stdout); fv != nil && *fv {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "FileVault is On: non-interactive `fdesetup authrestart` requires credentials over SSH TTY (`ssh <node> sudo fdesetup authrestart`), or use macOS 26 Tahoe pre-boot SSH unlock after a normal reboot",
				})
				return
			}
		}
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":      true,
		"mode":    "shutdown -r now",
		"dry_run": s.runner.DryRun(),
	})

	go func() {
		time.Sleep(400 * time.Millisecond)
		stopCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if stopped := tart.StopAllRunning(stopCtx, s.runner); len(stopped) > 0 {
			s.logger.Info("stopped Tart VMs before reboot", "vms", stopped)
		}
		cancel()

		rebCtx, rebCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rebCancel()
		if _, err := s.runner.Mutate(rebCtx, "remote node reboot", "shutdown", "-r", "now"); err != nil {
			s.logger.Error("remote reboot failed", "err", err)
			s.broadcastSSE("error", map[string]string{"action": "reboot", "error": err.Error()})
		}
	}()
}

func (s *Server) handleDisplay(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action        string `json:"action"` // "on" or "off"
		Width         int    `json:"width,omitempty"`
		Height        int    `json:"height,omitempty"`
		RefreshHz     int    `json:"refresh_hz,omitempty"`
		HiDPI         bool   `json:"hidpi,omitempty"`
		ScreenSharing bool   `json:"screen_sharing,omitempty"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	switch strings.ToLower(body.Action) {
	case "on":
		active, err := s.displayClient.TurnOn(r.Context(), display.Spec{
			Width:     body.Width,
			Height:    body.Height,
			RefreshHz: body.RefreshHz,
			HiDPI:     body.HiDPI,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		ssWarn := ""
		if body.ScreenSharing {
			if err := display.SetScreenSharing(r.Context(), s.runner, true); err != nil {
				ssWarn = err.Error()
			}
		}
		s.invalidateCache()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "display": active, "screen_sharing_warning": ssWarn})
	case "off":
		if err := s.displayClient.TurnOff(r.Context()); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		s.invalidateCache()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be 'on' or 'off'"})
	}
}

func (s *Server) handleTart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"` // "start", "stop", "delete"
		Name   string `json:"name"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action and name are required"})
		return
	}
	var err error
	switch strings.ToLower(body.Action) {
	case "start":
		err = tart.StartHeadless(r.Context(), s.runner, body.Name, s.opts.MaxMacOSVMs)
	case "stop":
		err = tart.Stop(r.Context(), s.runner, body.Name)
	case "delete":
		err = tart.Delete(r.Context(), s.runner, body.Name)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be start, stop, or delete"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.invalidateCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "name": body.Name})
}

// invalidateCache follows a mutating action: mark both values stale and
// start collecting the post-action state right away.
func (s *Server) invalidateCache() {
	s.snapshot.invalidate()
	s.doc.invalidate()
	s.snapshot.refresh(s.baseCtx, collectTimeout, s.collectSnapshot)
	s.doc.refresh(s.baseCtx, collectTimeout, s.collectDoctor)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// LaunchDaemonPlist renders the LaunchDaemon XML for persistent `noglass agent run`.
func LaunchDaemonPlist(binPath, profilePath, listenAddr, token string) string {
	args := []string{binPath, "agent", "run", "--listen", listenAddr}
	if profilePath != "" {
		args = append(args, "-f", profilePath)
	}
	var argXML strings.Builder
	for _, a := range args {
		fmt.Fprintf(&argXML, "        <string>%s</string>\n", xmlEscape(a))
	}
	envBlock := ""
	if token != "" {
		envBlock = fmt.Sprintf("    <key>EnvironmentVariables</key>\n    <dict>\n        <key>NOGLASS_AGENT_TOKEN</key>\n        <string>%s</string>\n    </dict>\n", xmlEscape(token))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
%s    </array>
%s    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>/var/log/noglass-agent.log</string>
    <key>StandardErrorPath</key>
    <string>/var/log/noglass-agent.err.log</string>
</dict>
</plist>
`, AgentLabel, argXML.String(), envBlock)
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// InstallDaemon writes and bootstraps /Library/LaunchDaemons/io.noglass.agent.plist.
// Requires a non-empty token to prevent deploying an unauthenticated root API.
func InstallDaemon(ctx context.Context, r execx.Runner, binPath, profilePath, listenAddr, token string) error {
	if token == "" {
		return fmt.Errorf("refusing to install LaunchDaemon without a bearer token (pass --token or NOGLASS_AGENT_TOKEN)")
	}
	if binPath == "" {
		binPath = "/usr/local/bin/noglass"
	}
	if listenAddr == "" {
		listenAddr = fmt.Sprintf(":%d", DefaultPort)
	}
	// Always 0600 root-only because plist embeds NOGLASS_AGENT_TOKEN
	plist := LaunchDaemonPlist(binPath, profilePath, listenAddr, token)
	if err := r.WriteFileOwned(AgentPlistPath, []byte(plist), fs.FileMode(0o600), 0o755, 0, 0); err != nil {
		return fmt.Errorf("write %s: %w", AgentPlistPath, err)
	}
	_, _ = r.Mutate(ctx, "bootout existing agent", "launchctl", "bootout", "system", AgentPlistPath)
	if !r.DryRun() {
		for i := 0; i < 10; i++ {
			if _, err := r.Run(ctx, "launchctl", "print", "system/"+AgentLabel); err != nil {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	if _, err := r.Mutate(ctx, "bootstrap noglass agent daemon", "launchctl", "bootstrap", "system", AgentPlistPath); err != nil {
		return fmt.Errorf("bootstrap agent daemon: %w", err)
	}
	return nil
}

// UninstallDaemon stops and removes the noglass agent LaunchDaemon.
func UninstallDaemon(ctx context.Context, r execx.Runner) error {
	_, _ = r.Mutate(ctx, "bootout noglass agent", "launchctl", "bootout", "system", AgentPlistPath)
	_, err := r.Mutate(ctx, "remove agent plist", "rm", "-f", AgentPlistPath)
	return err
}
