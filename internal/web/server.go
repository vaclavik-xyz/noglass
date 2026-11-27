package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/display"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
)

//go:embed static/index.html
var indexHTMLTemplate string

//go:embed static/*
var staticFS embed.FS

// Options configures the embedded Fleet Control Plane web server.
type Options struct {
	ListenAddr     string
	PollInterval   time.Duration
	Version        string
	DashboardToken string // Required when binding outside loopback
}

// Server serves the embedded noglass Web Dashboard with DNS-rebinding protection,
// CSRF token enforcement, and a single shared background fleet poller.
type Server struct {
	opts      Options
	manager   *fleet.Manager
	logger    *slog.Logger
	csrfToken string

	allowedHosts map[string]bool

	pollMu   sync.RWMutex
	lastSnap *fleet.Snapshot
	lastErr  error

	sseMu   sync.Mutex
	clients map[chan []byte]struct{}
}

// IsLoopbackListen returns true if listenAddr binds exclusively to loopback.
func IsLoopbackListen(listenAddr string) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
		return true
	}
	return false
}

// NewServer constructs a Control Plane web server.
// Refuses non-loopback binds unless DashboardToken is configured.
func NewServer(opts Options, mgr *fleet.Manager, logger *slog.Logger) (*Server, error) {
	if opts.ListenAddr == "" {
		opts.ListenAddr = "127.0.0.1:8742"
	}
	if !IsLoopbackListen(opts.ListenAddr) && opts.DashboardToken == "" {
		return nil, fmt.Errorf("refusing to bind dashboard on non-loopback %q without --dashboard-token (or NOGLASS_DASHBOARD_TOKEN)", opts.ListenAddr)
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 10 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}

	rawToken := make([]byte, 24)
	if _, err := rand.Read(rawToken); err != nil {
		return nil, err
	}

	allowed := map[string]bool{
		"localhost": true,
		"127.0.0.1": true,
		"::1":       true,
	}
	if h, _, err := net.SplitHostPort(opts.ListenAddr); err == nil && h != "" && h != "0.0.0.0" && h != "::" {
		allowed[strings.ToLower(h)] = true
	}

	return &Server{
		opts:         opts,
		manager:      mgr,
		logger:       logger,
		csrfToken:    hex.EncodeToString(rawToken),
		allowedHosts: allowed,
		clients:      map[chan []byte]struct{}{},
	}, nil
}

// CSRFToken exposes the generated session CSRF token (primarily for unit tests).
func (s *Server) CSRFToken() string { return s.csrfToken }

// Handler builds the HTTP mux wrapped in Host/Origin/CSRF/Auth guards.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /api/fleet", s.handleFleet)
	mux.HandleFunc("GET /api/fleet/stream", s.handleFleetStream)
	mux.HandleFunc("POST /api/nodes/{host}/battery-limit", s.requireMutationGuards(s.handleBatteryLimit))
	mux.HandleFunc("POST /api/nodes/{host}/reboot", s.requireMutationGuards(s.handleReboot))
	mux.HandleFunc("POST /api/nodes/{host}/display", s.requireMutationGuards(s.handleDisplay))
	mux.HandleFunc("POST /api/nodes/{host}/tart", s.requireMutationGuards(s.handleTart))
	return s.hostAndAuthMiddleware(mux)
}

// Run starts the single shared fleet poller and HTTP server until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	go s.sharedPollLoop(ctx)

	srv := &http.Server{
		Addr:              s.opts.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("noglass control plane dashboard running", "url", "http://"+s.opts.ListenAddr)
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

func (s *Server) hostAndAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Prevent DNS rebinding: Host header must match loopback or configured listen host.
		reqHost := r.Host
		if h, _, err := net.SplitHostPort(reqHost); err == nil {
			reqHost = h
		}
		reqHost = strings.Trim(strings.ToLower(reqHost), "[]")
		if !s.allowedHosts[reqHost] {
			http.Error(w, "forbidden: disallowed Host header (DNS rebinding guard)", http.StatusForbidden)
			return
		}

		// Optional Basic/Bearer auth when exposed beyond loopback
		if s.opts.DashboardToken != "" {
			authorized := false
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				if subtle.ConstantTimeCompare([]byte(auth[7:]), []byte(s.opts.DashboardToken)) == 1 {
					authorized = true
				}
			}
			if _, pass, ok := r.BasicAuth(); ok {
				if subtle.ConstantTimeCompare([]byte(pass), []byte(s.opts.DashboardToken)) == 1 {
					authorized = true
				}
			}
			if !authorized {
				w.Header().Set("WWW-Authenticate", `Basic realm="noglass"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireMutationGuards(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 1. Strict JSON Content-Type
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		// 2. Verify Origin header matches allowed Host if present (blocks cross-site fetch)
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !s.allowedHosts[strings.ToLower(u.Hostname())] {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden Origin"})
				return
			}
		}

		// 3. Verify per-session CSRF token injected into index.html
		provided := r.Header.Get("X-Noglass-CSRF")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(s.csrfToken)) != 1 {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid or missing CSRF token"})
			return
		}

		next(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	rendered := strings.Replace(indexHTMLTemplate, "__NOGLASS_CSRF_TOKEN__", s.csrfToken, 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, rendered)
}

func (s *Server) sharedPollLoop(ctx context.Context) {
	pollOnce := func() {
		snap, err := s.manager.Poll(ctx)
		s.pollMu.Lock()
		if err == nil {
			s.lastSnap = &snap
		}
		s.lastErr = err
		s.pollMu.Unlock()

		if err == nil {
			s.broadcastFleet(snap)
		}
	}

	pollOnce()
	ticker := time.NewTicker(s.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pollOnce()
		}
	}
}

func (s *Server) broadcastFleet(snap fleet.Snapshot) {
	data, err := json.Marshal(map[string]any{
		"version": s.opts.Version,
		"fleet":   snap,
	})
	if err != nil {
		return
	}
	msg := []byte(fmt.Sprintf("event: fleet\ndata: %s\n\n", data))
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		snap, err := s.manager.Poll(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		s.pollMu.Lock()
		s.lastSnap = &snap
		s.lastErr = nil
		s.pollMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"version": s.opts.Version, "fleet": snap})
		return
	}

	s.pollMu.RLock()
	snap := s.lastSnap
	s.pollMu.RUnlock()
	if snap == nil {
		fresh, err := s.manager.Poll(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		snap = &fresh
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": s.opts.Version, "fleet": *snap})
}

func (s *Server) handleFleetStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan []byte, 4)
	s.sseMu.Lock()
	s.clients[ch] = struct{}{}
	s.sseMu.Unlock()
	defer func() {
		s.sseMu.Lock()
		delete(s.clients, ch)
		s.sseMu.Unlock()
	}()

	// Immediately push latest cached snapshot
	s.pollMu.RLock()
	snap := s.lastSnap
	s.pollMu.RUnlock()
	if snap != nil {
		if data, err := json.Marshal(map[string]any{"version": s.opts.Version, "fleet": *snap}); err == nil {
			_, _ = fmt.Fprintf(w, "event: fleet\ndata: %s\n\n", data)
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

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	return json.NewDecoder(r.Body).Decode(dst)
}

func (s *Server) handleBatteryLimit(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	var body struct {
		Limit int `json:"limit"`
	}
	if err := decodeBody(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	msg, err := s.manager.SetBatteryLimit(r.Context(), host, body.Limit)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func (s *Server) handleReboot(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	var body struct {
		AuthRestart bool `json:"auth_restart"`
	}
	if err := decodeBody(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	mode, err := s.manager.RebootNode(r.Context(), host, body.AuthRestart)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "mode": mode})
}

func (s *Server) handleDisplay(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	var body struct {
		Action        string `json:"action"`
		Width         int    `json:"width"`
		Height        int    `json:"height"`
		HiDPI         bool   `json:"hidpi"`
		ScreenSharing bool   `json:"screen_sharing"`
	}
	if err := decodeBody(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	err := s.manager.SetDisplay(r.Context(), host, body.Action, display.Spec{
		Width:  body.Width,
		Height: body.Height,
		HiDPI:  body.HiDPI,
	}, body.ScreenSharing)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action})
}

func (s *Server) handleTart(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	var body struct {
		Action string `json:"action"`
		Name   string `json:"name"`
	}
	if err := decodeBody(w, r, &body); err != nil || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action and name are required"})
		return
	}
	if err := s.manager.TartAction(r.Context(), host, body.Action, body.Name); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "name": body.Name})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
