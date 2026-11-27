package display

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

type fakeBackend struct {
	available bool
	active    *ActiveDisplay
}

func (f *fakeBackend) Available() bool { return f.available }
func (f *fakeBackend) Create(spec Spec) (ActiveDisplay, error) {
	a := ActiveDisplay{DisplayID: 42, Spec: spec.WithDefaults()}
	f.active = &a
	return a, nil
}
func (f *fakeBackend) Destroy() error {
	f.active = nil
	return nil
}
func (f *fakeBackend) Active() *ActiveDisplay {
	if f.active == nil {
		return nil
	}
	cp := *f.active
	return &cp
}

func TestSpecValidationAndHelperServer(t *testing.T) {
	if err := (Spec{Width: 1920, Height: 1080, RefreshHz: 60}).Validate(); err != nil {
		t.Fatalf("expected valid spec: %v", err)
	}
	if err := (Spec{Width: 100, Height: 1080, RefreshHz: 60}).Validate(); err == nil {
		t.Fatal("expected width validation error")
	}

	fb := &fakeBackend{available: true}
	sock := filepath.Join(t.TempDir(), "gui.sock")
	srv := NewHelperServer(sock, fb, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Run(ctx) }()

	// Also exercise HTTP handler directly without waiting on socket startup race
	h := srv.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/on", strings.NewReader(`{"width":1920,"height":1080,"hidpi":true}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"display_id":42`) {
		t.Fatalf("expected 200 with display_id 42, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cgvirtualdisplay_available":true`) {
		t.Fatalf("unexpected /status response: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/off", nil))
	if rec.Code != http.StatusOK || fb.Active() != nil {
		t.Fatalf("expected display destroyed, got %d active=%+v", rec.Code, fb.Active())
	}
}

func TestLaunchAgentPlist(t *testing.T) {
	xml := LaunchAgentPlist("/usr/local/bin/noglass", "/tmp/noglass-gui.sock")
	for _, want := range []string{HelperLabel, "<string>Aqua</string>", "gui-helper", "/tmp/noglass-gui.sock"} {
		if !strings.Contains(xml, want) {
			t.Fatalf("LaunchAgent plist missing %q:\n%s", want, xml)
		}
	}
}
