package tailscale

import (
	"context"
	"io/fs"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// fileRunner serves ReadFile from a map; everything else is absent.
type fileRunner struct{ files map[string]string }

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
func (f fileRunner) Stat(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
func (f fileRunner) LookPath(string) (string, error)  { return "", fs.ErrNotExist }
func (f fileRunner) IsRoot() bool                     { return false }
func (f fileRunner) DryRun() bool                     { return false }
func (f fileRunner) Actions() []string                { return nil }

func TestInspectDetectsBrewServicesDaemon(t *testing.T) {
	plist := `<plist><dict><key>KeepAlive</key><true/><key>Label</key><string>sh.brew.tailscale</string></dict></plist>`
	st := Inspect(context.Background(), fileRunner{files: map[string]string{BrewServiceDaemonPlist: plist}})
	if !st.SystemDaemon || st.DaemonPlistPath != BrewServiceDaemonPlist || !st.DaemonKeepAlive {
		t.Fatalf("brew services daemon not detected: %+v", st)
	}
}
