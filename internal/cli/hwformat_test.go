package cli

import (
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/sysinfo"
)

func TestResolveHardwareFormat(t *testing.T) {
	t.Setenv(hardwareFormatEnv, "")
	if f, err := resolveHardwareFormat(""); err != nil || f != sysinfo.DefaultHardwareFormat {
		t.Fatalf("default: %q %v", f, err)
	}
	t.Setenv(hardwareFormatEnv, "{name}")
	if f, _ := resolveHardwareFormat(""); f != "{name}" {
		t.Fatalf("env must apply: %q", f)
	}
	if f, _ := resolveHardwareFormat("{chip}"); f != "{chip}" {
		t.Fatalf("flag must win over env: %q", f)
	}
	if _, err := resolveHardwareFormat("{cpu}"); err == nil {
		t.Fatal("unknown token must be rejected")
	}
}
