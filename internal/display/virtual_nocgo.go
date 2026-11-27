//go:build !darwin || !cgo

package display

import "fmt"

type stubBackend struct{}

func NewBackend() Backend {
	return &stubBackend{}
}

func (s *stubBackend) Available() bool { return false }

func (s *stubBackend) Create(spec Spec) (ActiveDisplay, error) {
	return ActiveDisplay{}, fmt.Errorf("CGVirtualDisplay requires a cgo-enabled macOS build (build natively with `make build`)")
}

func (s *stubBackend) Destroy() error        { return nil }
func (s *stubBackend) Active() *ActiveDisplay { return nil }
