package system

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/vaclavik-xyz/noglass/internal/config"
	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// failRunner fails Mutate for the listed commands and records every call.
type failRunner struct {
	fail    map[string]bool
	mdutilS string
	calls   []string
}

func (f *failRunner) Run(_ context.Context, name string, args ...string) (execx.CmdResult, error) {
	if name == "mdutil" {
		return execx.CmdResult{Stdout: f.mdutilS}, nil
	}
	return execx.CmdResult{}, nil
}
func (f *failRunner) Mutate(_ context.Context, _ string, name string, args ...string) (execx.CmdResult, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.fail[name] {
		return execx.CmdResult{}, errors.New("exit status 1")
	}
	return execx.CmdResult{}, nil
}
func (f *failRunner) MutateInteractive(context.Context, string, string, ...string) error { return nil }
func (f *failRunner) WriteFile(string, []byte, fs.FileMode) error                        { return nil }
func (f *failRunner) WriteFileOwned(string, []byte, fs.FileMode, fs.FileMode, int, int) error {
	return nil
}
func (f *failRunner) ReadFile(string) ([]byte, error)  { return nil, fs.ErrNotExist }
func (f *failRunner) Stat(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
func (f *failRunner) LookPath(string) (string, error)  { return "", fs.ErrNotExist }
func (f *failRunner) IsRoot() bool                     { return false }
func (f *failRunner) DryRun() bool                     { return false }
func (f *failRunner) Actions() []string                { return nil }

func fullDebloat() config.DebloatConfig {
	return config.DebloatConfig{
		DisableSpotlight:   true,
		DisableTimeMachine: true,
		DisableScreenSaver: true,
		DisableSiri:        true,
		AutoOSUpdates:      "download-only",
	}
}

func TestApplyDebloatContinuesAfterFailure(t *testing.T) {
	r := &failRunner{fail: map[string]bool{"mdutil": true, "tmutil": true}}
	changes, err := ApplyDebloat(context.Background(), r, fullDebloat())
	if err == nil || !strings.Contains(err.Error(), "spotlight") || !strings.Contains(err.Error(), "time machine") {
		t.Fatalf("expected both spotlight and time machine errors, got %v", err)
	}
	want := []string{"disabled screen saver", "disabled Siri", "set OS updates to download-only (no surprise reboots)"}
	if strings.Join(changes, "|") != strings.Join(want, "|") {
		t.Fatalf("later steps should still run; changes=%v", changes)
	}
}

func TestApplyDebloatSpotlightDataVolumeErrorIgnoredWhenRootDisabled(t *testing.T) {
	r := &failRunner{fail: map[string]bool{"mdutil": true}, mdutilS: "/:\n\tIndexing disabled.\n"}
	changes, err := ApplyDebloat(context.Background(), r, config.DebloatConfig{DisableSpotlight: true})
	if err != nil || len(changes) != 1 {
		t.Fatalf("mdutil -a failure with / disabled should count as success: changes=%v err=%v", changes, err)
	}
}
