package system

import (
	"context"
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

func TestRenderSSHDropInAndMergeKeys(t *testing.T) {
	if !strings.HasPrefix(SSHDropInPath, "/etc/ssh/sshd_config.d/00-") {
		t.Fatalf("expected sshd drop-in to sort before 100-*.conf, got %s", SSHDropInPath)
	}

	drop := RenderSSHDropIn(config.SSHConfig{
		PasswordAuth:       config.BoolPtr(false),
		ClientAliveSeconds: 60,
	})
	if !strings.Contains(drop, "PasswordAuthentication no") || !strings.Contains(drop, "ClientAliveInterval 60") {
		t.Fatalf("unexpected sshd drop-in:\n%s", drop)
	}

	existing := "ssh-ed25519 AAAA1 user@a\n"
	merged, added := MergeAuthorizedKeys(existing, []string{
		"ssh-ed25519 AAAA1 user@a",
		"ssh-ed25519 AAAA2 user@b",
	})
	if added != 1 {
		t.Fatalf("expected 1 added key, got %d", added)
	}
	if !strings.Contains(merged, "AAAA2") {
		t.Fatalf("merged keys missing new key: %s", merged)
	}
}

func TestHasValidSSHPublicKeyAndLockoutGuard(t *testing.T) {
	if HasValidSSHPublicKey("# comment only\n\n") {
		t.Fatal("comment should not count as valid SSH public key")
	}
	if !HasValidSSHPublicKey("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest user@host\n") {
		t.Fatal("valid ed25519 key not recognized")
	}

	// Ensure ApplySSH with dry-run + explicit key succeeds when disabling password auth
	r := execx.NewOSRunner(true)
	_, err := ApplySSH(context.Background(), r, config.SSHConfig{
		PasswordAuth:   config.BoolPtr(false),
		AuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest user@host"},
	})
	if err != nil {
		t.Fatalf("ApplySSH with valid key should succeed in dry-run: %v", err)
	}
}
