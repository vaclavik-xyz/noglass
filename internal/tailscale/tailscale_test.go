package tailscale

import "testing"

func TestEnsureKeepAlivePlist(t *testing.T) {
	without := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.tailscale.tailscaled</string>
    <key>RunAtLoad</key>
    <true/>
</dict>
</plist>
`
	if HasKeepAlive(without) {
		t.Fatal("expected HasKeepAlive=false")
	}
	patched := EnsureKeepAlivePlist(without)
	if !HasKeepAlive(patched) {
		t.Fatalf("expected HasKeepAlive=true after patch, got:\n%s", patched)
	}
	// Idempotent second call
	if second := EnsureKeepAlivePlist(patched); second != patched {
		t.Fatal("EnsureKeepAlivePlist should be idempotent")
	}
}
