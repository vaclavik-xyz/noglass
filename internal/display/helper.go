package display

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

const (
	DefaultSocketPath = "/tmp/noglass-gui.sock"
	HelperLabel       = "io.noglass.gui-helper"
)

// Spec describes the requested virtual display geometry.
type Spec struct {
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	RefreshHz int    `json:"refresh_hz"`
	HiDPI     bool   `json:"hidpi"`
	Name      string `json:"name,omitempty"`
}

func (s Spec) WithDefaults() Spec {
	if s.Width <= 0 {
		s.Width = 1920
	}
	if s.Height <= 0 {
		s.Height = 1080
	}
	if s.RefreshHz <= 0 {
		s.RefreshHz = 60
	}
	if s.Name == "" {
		s.Name = "noglass Virtual Display"
	}
	return s
}

func (s Spec) Validate() error {
	maxW, maxH := 7680, 4320
	if s.HiDPI {
		// HiDPI doubles pixel dimensions internally
		maxW, maxH = 3840, 2160
	}
	if s.Width < 640 || s.Width > maxW {
		return fmt.Errorf("width must be between 640 and %d (hidpi=%v), got %d", maxW, s.HiDPI, s.Width)
	}
	if s.Height < 480 || s.Height > maxH {
		return fmt.Errorf("height must be between 480 and %d (hidpi=%v), got %d", maxH, s.HiDPI, s.Height)
	}
	if s.RefreshHz < 24 || s.RefreshHz > 120 {
		return fmt.Errorf("refresh_hz must be between 24 and 120, got %d", s.RefreshHz)
	}
	return nil
}

// ActiveDisplay describes a live virtual monitor created inside the Aqua session.
type ActiveDisplay struct {
	DisplayID uint32    `json:"display_id"`
	Spec      Spec      `json:"spec"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// HelperStatus is returned by gui-helper's GET /status endpoint.
type HelperStatus struct {
	HelperRunning       bool           `json:"helper_running"`
	Available           bool           `json:"cgvirtualdisplay_available"`
	Active              *ActiveDisplay `json:"active,omitempty"`
	ScreenSharingActive bool           `json:"screen_sharing_active"`
	SocketPath          string         `json:"socket_path"`
}

// Backend abstracts CoreGraphics virtual display lifecycle for unit testing and cgo/non-cgo builds.
type Backend interface {
	Available() bool
	Create(spec Spec) (ActiveDisplay, error)
	Destroy() error
	Active() *ActiveDisplay
}

// HelperServer runs inside the user's Aqua GUI session (LaunchAgent) and listens on a Unix socket
// so both the root `noglass agent` and local CLI can toggle virtual displays on demand.
type HelperServer struct {
	socketPath string
	backend    Backend
	runner     execx.Runner
	logger     *slog.Logger
}

func NewHelperServer(socketPath string, backend Backend, r execx.Runner, logger *slog.Logger) *HelperServer {
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	if backend == nil {
		backend = NewBackend()
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &HelperServer{
		socketPath: socketPath,
		backend:    backend,
		runner:     r,
		logger:     logger,
	}
}

func (s *HelperServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", s.handleStatus)
	mux.HandleFunc("POST /on", s.handleOn)
	mux.HandleFunc("POST /off", s.handleOff)
	return mux
}

// Run binds the Unix domain socket and serves until ctx is cancelled.
func (s *HelperServer) Run(ctx context.Context) error {
	_ = os.Remove(s.socketPath)
	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", s.socketPath, err)
	}
	// Allow root agent (LaunchDaemon) and owning user to communicate over the socket.
	_ = os.Chmod(s.socketPath, 0o660)

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("noglass gui-helper listening", "socket", s.socketPath, "cgvirtualdisplay", s.backend.Available())
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		_ = s.backend.Destroy()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := srv.Shutdown(shutCtx)
		_ = os.Remove(s.socketPath)
		return err
	case err := <-errCh:
		_ = s.backend.Destroy()
		_ = os.Remove(s.socketPath)
		return err
	}
}

func (s *HelperServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	st := HelperStatus{
		HelperRunning:       true,
		Available:           s.backend.Available(),
		Active:              s.backend.Active(),
		ScreenSharingActive: isScreenSharingRunning(r.Context(), s.runner),
		SocketPath:          s.socketPath,
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *HelperServer) handleOn(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var spec Spec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	active, err := s.backend.Create(spec)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	active.CreatedAt = time.Now().UTC()
	s.logger.Info("created virtual display", "display_id", active.DisplayID, "res", fmt.Sprintf("%dx%d@%dHz", spec.Width, spec.Height, spec.RefreshHz), "hidpi", spec.HiDPI)
	writeJSON(w, http.StatusOK, active)
}

func (s *HelperServer) handleOff(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.Destroy(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.logger.Info("destroyed virtual display")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func isScreenSharingRunning(ctx context.Context, r execx.Runner) bool {
	if r == nil {
		return false
	}
	// Screen Sharing is on-demand on macOS; check print-disabled rather than only state=running.
	if res, err := r.Run(ctx, "launchctl", "print-disabled", "system"); err == nil {
		if strings.Contains(res.Stdout, `"com.apple.screensharing" => enabled`) ||
			strings.Contains(res.Stdout, `"com.apple.screensharing" => false`) {
			return true
		}
	}
	res, err := r.Run(ctx, "launchctl", "print", "system/com.apple.screensharing")
	return err == nil && strings.Contains(res.Stdout, "state = running")
}

// Client talks to a running gui-helper over its Unix domain socket.
type Client struct {
	socketPath string
	http       *http.Client
}

func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	return &Client{
		socketPath: socketPath,
		http: &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socketPath)
				},
			},
		},
	}
}

func (c *Client) Status(ctx context.Context) (HelperStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/status", nil)
	if err != nil {
		return HelperStatus{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return HelperStatus{HelperRunning: false, SocketPath: c.socketPath}, err
	}
	defer resp.Body.Close()
	var st HelperStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return HelperStatus{}, err
	}
	return st, nil
}

func (c *Client) TurnOn(ctx context.Context, spec Spec) (ActiveDisplay, error) {
	body, err := json.Marshal(spec.WithDefaults())
	if err != nil {
		return ActiveDisplay{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/on", bytes.NewReader(body))
	if err != nil {
		return ActiveDisplay{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return ActiveDisplay{}, fmt.Errorf("gui-helper unreachable at %s (install & start it inside an Aqua session via `noglass gui-helper install`): %w", c.socketPath, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return ActiveDisplay{}, fmt.Errorf("gui-helper: %s (HTTP %d)", e.Error, resp.StatusCode)
	}
	var active ActiveDisplay
	if err := json.NewDecoder(resp.Body).Decode(&active); err != nil {
		return ActiveDisplay{}, err
	}
	return active, nil
}

func (c *Client) TurnOff(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/off", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gui-helper unreachable at %s: %w", c.socketPath, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("gui-helper off failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

// LaunchAgentPath returns ~/Library/LaunchAgents/io.noglass.gui-helper.plist.
func LaunchAgentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", HelperLabel+".plist"), nil
}

// LaunchAgentPlist renders the Aqua user-session LaunchAgent XML with XML escaping
// and user-private log paths under ~/Library/Logs.
func LaunchAgentPlist(binPath, socketPath string) string {
	if binPath == "" {
		binPath = "/usr/local/bin/noglass"
	}
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	logDir := "/tmp"
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		logDir = filepath.Join(home, "Library", "Logs")
	}
	esc := func(s string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;").Replace(s)
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>LimitLoadToSessionType</key>
    <string>Aqua</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
        <string>gui-helper</string>
        <string>run</string>
        <string>--socket</string>
        <string>%s</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>%s</string>
    <key>StandardErrorPath</key>
    <string>%s</string>
</dict>
</plist>
`, HelperLabel, esc(binPath), esc(socketPath), esc(filepath.Join(logDir, "noglass-gui-helper.log")), esc(filepath.Join(logDir, "noglass-gui-helper.err.log")))
}

// InstallLaunchAgent installs and bootstraps gui-helper in the current user's Aqua session.
func InstallLaunchAgent(ctx context.Context, r execx.Runner, binPath, socketPath string) (string, error) {
	if os.Geteuid() == 0 && !r.DryRun() {
		return "", fmt.Errorf("do not run `noglass gui-helper install` with sudo — run it as the logged-in Aqua GUI user")
	}
	plistPath, err := LaunchAgentPath()
	if err != nil {
		return "", err
	}
	if err := r.WriteFile(plistPath, []byte(LaunchAgentPlist(binPath, socketPath)), 0o644); err != nil {
		return "", err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_, _ = r.Mutate(ctx, "bootout existing gui-helper", "launchctl", "bootout", domain, plistPath)
	if !r.DryRun() {
		time.Sleep(300 * time.Millisecond)
	}
	if _, err := r.Mutate(ctx, "bootstrap gui-helper LaunchAgent", "launchctl", "bootstrap", domain, plistPath); err != nil {
		return plistPath, fmt.Errorf("bootstrap LaunchAgent: %w", err)
	}
	return plistPath, nil
}

// SetScreenSharing enables or disables Apple's built-in Screen Sharing (VNC) daemon.
func SetScreenSharing(ctx context.Context, r execx.Runner, enabled bool) error {
	const plist = "/System/Library/LaunchDaemons/com.apple.screensharing.plist"
	if enabled {
		_, _ = r.Mutate(ctx, "enable Screen Sharing service", "launchctl", "enable", "system/com.apple.screensharing")
		_, err := r.Mutate(ctx, "bootstrap Screen Sharing (VNC)", "launchctl", "bootstrap", "system", plist)
		return err
	}
	_, err := r.Mutate(ctx, "disable Screen Sharing (VNC)", "launchctl", "disable", "system/com.apple.screensharing")
	return err
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
