package tailscale

import (
	"context"
	"io/fs"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// fileRunner serves ReadFile from a map; everything else is absent.
type fileRunner struct {
	files      map[string]string
	unreadable map[string]bool // exist (Stat ok) but ReadFile fails
}

func (f fileRunner) Run(context.Context, string, ...string) (execx.CmdResult, error) {
	return execx.CmdResult{}, fs.ErrNotExist
}
func (f fileRunner) Mutate(context.Context, string, string, ...string) (execx.CmdResult, error) {
	return execx.CmdResult{}, nil
}
func (f fileRunner) MutateInteractive(context.Context, string, string, ...string) error { return nil }
func (f fileRunner) WriteFile(string, []byte, fs.FileMode) error                        { return nil }
func (f fileRunner) WriteFileOwned(string, []byte, fs.FileMode, fs.FileMode, int, int) error {
	return nil
}
func (f fileRunner) ReadFile(p string) ([]byte, error) {
	if s, ok := f.files[p]; ok {
		return []byte(s), nil
	}
	return nil, fs.ErrNotExist
}
func (f fileRunner) Stat(p string) (fs.FileInfo, error) {
	if f.unreadable[p] {
		return nil, nil
	}
	return nil, fs.ErrNotExist
}
func (f fileRunner) LookPath(string) (string, error) { return "", fs.ErrNotExist }
func (f fileRunner) IsRoot() bool                    { return false }
func (f fileRunner) DryRun() bool                    { return false }
func (f fileRunner) Actions() []string               { return nil }

func TestInspectDetectsBrewServicesDaemon(t *testing.T) {
	plist := `<plist><dict><key>KeepAlive</key><true/><key>Label</key><string>sh.brew.tailscale</string></dict></plist>`
	st := Inspect(context.Background(), fileRunner{files: map[string]string{BrewServiceDaemonPlist: plist}})
	if !st.SystemDaemon || st.DaemonPlistPath != BrewServiceDaemonPlist || !st.DaemonKeepAlive {
		t.Fatalf("brew services daemon not detected: %+v", st)
	}
}

func TestInspectTreatsUnreadablePlistAsInstalled(t *testing.T) {
	// install-system-daemon writes the plist as mode 0700; a non-root doctor
	// must not report the daemon as missing.
	st := Inspect(context.Background(), fileRunner{unreadable: map[string]bool{SystemDaemonPlist: true}})
	if !st.SystemDaemon || !st.DaemonPlistUnreadable || st.DaemonPlistPath != SystemDaemonPlist {
		t.Fatalf("unreadable plist not treated as installed daemon: %+v", st)
	}
}
