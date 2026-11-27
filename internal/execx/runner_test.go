package execx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	dummyKey := "tskey" + "-auth-k12345"
	in := `tailscale up --authkey=` + dummyKey + ` --ssh && NOGLASS_AGENT_TOKEN='supersecret' noglass agent install`
	got := RedactSecrets(in)
	if strings.Contains(got, "k12345") || strings.Contains(got, "supersecret") {
		t.Fatalf("secrets leaked after redaction: %s", got)
	}
}

func TestOSRunnerConcurrentMutateRace(t *testing.T) {
	r := NewOSRunner(true)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.Mutate(context.Background(), "concurrent", "echo", "ok")
			_ = r.Actions()
		}()
	}
	wg.Wait()
	if len(r.Actions()) != 20 {
		t.Fatalf("expected 20 recorded actions, got %d", len(r.Actions()))
	}
}

func TestAtomicWriteFileTightensPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.plist")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewOSRunner(false)
	if err := r.WriteFile(path, []byte("new-with-token"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected tightened mode 0600 on overwrite, got %04o", perm)
	}
}
