package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
	"github.com/vaclavik-xyz/noglass/internal/fleet"
)

func TestWebSecurityGuards(t *testing.T) {
	mgr := fleet.NewManager(fleet.Options{}, execx.NewOSRunner(true))

	// 1. Refuse non-loopback bind without dashboard token
	if _, err := NewServer(Options{ListenAddr: "0.0.0.0:8742"}, mgr, nil); err == nil {
		t.Fatal("expected error when binding non-loopback without dashboard token")
	}

	// 2. Loopback bind succeeds
	srv, err := NewServer(Options{ListenAddr: "127.0.0.1:8742", Version: "v0.3-test"}, mgr, nil)
	if err != nil {
		t.Fatalf("NewServer loopback failed: %v", err)
	}
	h := srv.Handler()

	// 3. DNS rebinding Host check blocks evil.com
	req := httptest.NewRequest(http.MethodGet, "http://evil.com:8742/", nil)
	req.Host = "evil.com:8742"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed Host header, got %d", rec.Code)
	}

	// 4. GET / injects CSRF token
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8742/", nil)
	req.Host = "127.0.0.1:8742"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), srv.CSRFToken()) {
		t.Fatalf("expected 200 HTML containing CSRF token, got %d", rec.Code)
	}

	// 5. POST with text/plain rejected (415)
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8742/api/nodes/100.1.2.3/reboot", bytes.NewBufferString(`{}`))
	req.Host = "127.0.0.1:8742"
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain POST, got %d", rec.Code)
	}

	// 6. POST with cross-site Origin rejected (403)
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8742/api/nodes/100.1.2.3/reboot", bytes.NewBufferString(`{}`))
	req.Host = "127.0.0.1:8742"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("X-Noglass-CSRF", srv.CSRFToken())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d", rec.Code)
	}

	// 7. POST without CSRF token rejected (403)
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8742/api/nodes/100.1.2.3/reboot", bytes.NewBufferString(`{}`))
	req.Host = "127.0.0.1:8742"
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d", rec.Code)
	}
}
