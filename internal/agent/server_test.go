package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/battery"
	"github.com/vaclavik-xyz/noglass/internal/battery/history"
	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

func TestAgentRequiresTokenByDefault(t *testing.T) {
	r := execx.NewOSRunner(true)
	if _, err := NewServer(Options{Version: "test"}, r, nil); err == nil {
		t.Fatal("expected NewServer to fail when Token is empty and AllowInsecureNoAuth is false")
	}
	if err := InstallDaemon(context.Background(), r, "", "", "", ""); err == nil {
		t.Fatal("expected InstallDaemon to refuse empty token")
	}
}

func TestAgentSecurityAndEndpoints(t *testing.T) {
	r := execx.NewOSRunner(true)
	srv, err := NewServer(Options{
		Version:   "v0.3.0-test",
		Token:     "secret-token",
		UPSConfig: config.UPSConfig{Enabled: true, WarnAtPercent: 30, ShutdownAtPercent: 15},
	}, r, nil)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	h := srv.Handler()

	// 1. Non-Tailscale IP blocked (403)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "192.168.1.50:54321"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for LAN IP, got %d", rec.Code)
	}

	// 2. Browser Origin header blocked (403 CSRF defense)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/actions/reboot", bytes.NewBufferString(`{}`))
	req.RemoteAddr = "100.115.61.124:54321"
	req.Header.Set("Origin", "https://attacker.example")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Origin header is present, got %d", rec.Code)
	}

	// 3. text/plain POST rejected (415)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/actions/reboot", bytes.NewBufferString(`{}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain POST, got %d", rec.Code)
	}

	// 4. Tailscale IPv4 & IPv6 ULA succeed on /healthz
	for _, remote := range []string{"100.115.61.124:54321", "[fd7a:115c:a1e0::1]:54321"} {
		req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr = remote
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
			t.Fatalf("expected 200 ok for %s, got %d: %s", remote, rec.Code, rec.Body.String())
		}
	}

	// 5. Missing Bearer prefix or wrong token -> 401
	for _, auth := range []string{"", "secret-token", "Bearer wrong"} {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/actions/reboot", bytes.NewBufferString(`{}`))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for auth=%q, got %d", auth, rec.Code)
		}
	}

	// 6. Valid bearer token + application/json -> 202 Accepted (dry-run safe)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/actions/reboot", bytes.NewBufferString(`{"auth_restart":false}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"shutdown -r now"`) {
		t.Fatalf("expected 202 with shutdown -r now, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLaunchDaemonPlist(t *testing.T) {
	xml := LaunchDaemonPlist("/usr/local/libexec/noglass/noglass", "/etc/noglass/profile.yaml", ":9742", "tok-secret")
	for _, want := range []string{AgentLabel, "/usr/local/libexec/noglass/noglass", "agent", "run", "/etc/noglass/profile.yaml", "<key>KeepAlive</key>", "NOGLASS_AGENT_TOKEN", "tok-secret"} {
		if !strings.Contains(xml, want) {
			t.Fatalf("plist missing %q:\n%s", want, xml)
		}
	}
}

func TestBatteryHistoryEndpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "battery-history.jsonl")
	// Ends yesterday so the log counts as current (not stale) at test time.
	day := time.Now().AddDate(0, 0, -3)
	for i := 0; i < 3; i++ {
		info := battery.Info{Present: true, DesignCapacityMah: 6249, MaxCapacityMah: 5560, HealthPercent: 89, CycleCount: 200 + i}
		if _, err := history.Append(path, history.FromInfo(info, day.AddDate(0, 0, i))); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := NewServer(Options{Version: "test", Token: "t", BatteryHistoryPath: path}, execx.NewOSRunner(true), nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	get := func(url string) (int, map[string]json.RawMessage) {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.RemoteAddr = "100.115.61.124:5000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var body map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	second := day.AddDate(0, 0, 1).Format(time.DateOnly)
	code, body := get("/api/v1/battery/history?since=" + second)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	var recs []history.Record
	var tr history.Trend
	json.Unmarshal(body["records"], &recs)
	json.Unmarshal(body["trend"], &tr)
	if len(recs) != 2 || recs[0].Date != second {
		t.Fatalf("since filter: %+v", recs)
	}
	if tr.Records != 3 || tr.HealthPer30d != nil || tr.Stale || tr.Label != "2d data" {
		t.Fatalf("trend must cover the full log and admit too little data: %+v", tr)
	}

	if code, _ := get("/api/v1/battery/history?since=soon"); code != http.StatusBadRequest {
		t.Fatalf("bad since: %d", code)
	}
}
