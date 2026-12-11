package tailscale

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefreshPlistEscapesScript(t *testing.T) {
	p := RefreshPlist()
	if !strings.Contains(p, "&amp;&amp;") || strings.Contains(p, "] && [") {
		t.Fatalf("script must be XML-escaped inside the plist:\n%s", p)
	}
	if !strings.Contains(p, "<integer>5</integer>") || !strings.Contains(p, RefreshLabel) {
		t.Fatalf("unexpected plist:\n%s", p)
	}
}

// The script is plain sh; run it against fake binaries to check that it only
// copies when versions differ and the plist really runs the copy.
func TestRefreshScriptCopiesOnlyNewerBinary(t *testing.T) {
	dir := t.TempDir()
	newBin := filepath.Join(dir, "brew-tailscaled")
	curBin := filepath.Join(dir, "daemon-tailscaled")
	plist := filepath.Join(dir, "daemon.plist")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(newBin, "#!/bin/sh\necho 1.106.4\n")
	write(curBin, "#!/bin/sh\necho 1.104.1\n")
	write(plist, "<string>"+curBin+"</string>")
	fakeBin := filepath.Join(dir, "bin")
	if err := os.Mkdir(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(fakeBin, "launchctl"), "#!/bin/sh\necho kicked \"$@\" >> "+filepath.Join(dir, "kick.log")+"\n")

	script := strings.NewReplacer(BrewTailscaled, newBin, DaemonTailscaled, curBin, SystemDaemonPlist, plist).Replace(RefreshScript())
	run := func() string {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+fakeBin+":/usr/bin:/bin")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
		return string(out)
	}

	if out := run(); !strings.Contains(out, "1.104.1 -> 1.106.4") {
		t.Fatalf("expected refresh, got %q", out)
	}
	if got, _ := exec.Command(curBin).Output(); strings.TrimSpace(string(got)) != "1.106.4" {
		t.Fatalf("daemon copy not replaced, reports %q", got)
	}
	if out := run(); out != "" {
		t.Fatalf("second run should be a no-op, got %q", out)
	}
	kicks, _ := os.ReadFile(filepath.Join(dir, "kick.log"))
	if strings.Count(string(kicks), "kicked") != 1 {
		t.Fatalf("expected exactly one kickstart, got %q", kicks)
	}
}
