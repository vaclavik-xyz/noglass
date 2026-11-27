package bootstrap

import (
	"strings"
	"testing"
)

func TestBuildRemoteCommandSafetyAndExitPropagation(t *testing.T) {
	dummyTSKey := "tskey" + "-auth-unit-test-placeholder"
	cmd := BuildRemoteCommand("/tmp/noglass-bootstrap.XyZ123", Options{
		Hostname:         "a2485-01",
		TailscaleAuthKey: dummyTSKey,
		InstallAgent:     true,
		AgentToken:       "tok-secret-abc",
		SkipDoctor:       false,
	}, true)

	// Must trap cleanup (preserves exit code instead of masking with `; rm -rf`),
	// install profile with 0600, install binary into root-owned libexec, and source secrets from 0600 file.
	for _, want := range []string{
		`trap 'rm -rf "$STAGING"' EXIT; set -eu`,
		`chmod 600 "$STAGING/secrets.env"`,
		`rm -f "$STAGING/secrets.env"`,
		`-m 0600 -o root -g wheel "$STAGING/profile.yaml" /etc/noglass/profile.yaml`,
		`/usr/local/libexec/noglass/noglass`,
		`--hostname 'a2485-01'`,
		`agent install --binary /usr/local/libexec/noglass/noglass -f /etc/noglass/profile.yaml`,
		`/usr/local/bin/noglass doctor`,
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("remote command missing %q:\n%s", want, cmd)
		}
	}

	// Secrets must NEVER appear directly in remote command argv!
	if strings.Contains(cmd, dummyTSKey) || strings.Contains(cmd, "tok-secret-abc") {
		t.Fatalf("secrets leaked into remote shell argv:\n%s", cmd)
	}
}
