package fleet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

func TestGetDoesNotLeakTokenAndPostSendsToken(t *testing.T) {
	var getAuth, postAuth, postCT string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			getAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"version":"v0.3"}`))
			return
		}
		postAuth = r.Header.Get("Authorization")
		postCT = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"custom agent error"}`))
	}))
	defer ts.Close()

	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())

	mgr := NewManager(Options{AgentPort: port, Token: "super-secret-fleet-token"}, execx.NewOSRunner(true))

	var out map[string]any
	if err := mgr.getJSON(context.Background(), ts.URL+"/api/v1/status", &out); err != nil {
		t.Fatalf("getJSON failed: %v", err)
	}
	if getAuth != "" {
		t.Fatalf("GET probe leaked Authorization header: %q", getAuth)
	}

	err := mgr.postJSON(context.Background(), ts.URL+"/api/v1/actions/reboot", map[string]bool{"auth_restart": false}, nil)
	if err == nil || !strings.Contains(err.Error(), "custom agent error") {
		t.Fatalf("expected parsed JSON error from agent, got %v", err)
	}
	if postAuth != "Bearer super-secret-fleet-token" || postCT != "application/json" {
		t.Fatalf("unexpected POST headers: auth=%q ct=%q", postAuth, postCT)
	}
}

func TestBaseURLIPv6Bracketed(t *testing.T) {
	mgr := NewManager(Options{AgentPort: 9742}, execx.NewOSRunner(true))
	if got := mgr.baseURL("fd7a:115c:a1e0::1"); got != "http://[fd7a:115c:a1e0::1]:9742" {
		t.Fatalf("expected bracketed IPv6 URL, got %q", got)
	}
}
