//go:build darwin && cgo

package display

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreGraphics
#include <stdlib.h>
#include <stdint.h>

int ng_vdisplay_available(void);
int ng_vdisplay_is_online(uint32_t displayID);
void* ng_vdisplay_create(uint32_t width, uint32_t height, uint32_t refresh, int hidpi,
                         const char* name, uint32_t* outDisplayID,
                         char* errBuf, size_t errBufLen);
void ng_vdisplay_destroy(void* handle);
*/
import "C"

import (
	"fmt"
	"sync"
	"unsafe"
)

// NativeBackend creates real CoreGraphics virtual displays via CGVirtualDisplay.
type NativeBackend struct {
	mu      sync.Mutex
	handle  unsafe.Pointer
	current *ActiveDisplay
}

func NewBackend() Backend {
	return &NativeBackend{}
}

func (b *NativeBackend) Available() bool {
	return C.ng_vdisplay_available() == 1
}

func (b *NativeBackend) Create(spec Spec) (ActiveDisplay, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	spec = spec.WithDefaults()
	cName := C.CString(spec.Name)
	defer C.free(unsafe.Pointer(cName))

	var dispID C.uint32_t
	errBuf := make([]byte, 256)
	hiDPI := C.int(0)
	if spec.HiDPI {
		hiDPI = 1
	}

	// Create new virtual display BEFORE destroying the old one so a failure keeps previous state intact.
	h := C.ng_vdisplay_create(
		C.uint32_t(spec.Width),
		C.uint32_t(spec.Height),
		C.uint32_t(spec.RefreshHz),
		hiDPI,
		cName,
		&dispID,
		(*C.char)(unsafe.Pointer(&errBuf[0])),
		C.size_t(len(errBuf)),
	)
	if h == nil {
		msg := C.GoString((*C.char)(unsafe.Pointer(&errBuf[0])))
		if msg == "" {
			msg = "failed to create CGVirtualDisplay"
		}
		return ActiveDisplay{}, fmt.Errorf("%s", msg)
	}

	if b.handle != nil {
		C.ng_vdisplay_destroy(b.handle)
	}
	active := ActiveDisplay{
		DisplayID: uint32(dispID),
		Spec:      spec,
	}
	b.handle = h
	b.current = &active
	return active, nil
}

func (b *NativeBackend) Destroy() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.handle != nil {
		C.ng_vdisplay_destroy(b.handle)
		b.handle = nil
		b.current = nil
	}
	return nil
}

func (b *NativeBackend) Active() *ActiveDisplay {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current == nil {
		return nil
	}
	// Detect if WindowServer restarted / terminated our virtual display out from under us.
	if C.ng_vdisplay_is_online(C.uint32_t(b.current.DisplayID)) == 0 {
		if b.handle != nil {
			C.ng_vdisplay_destroy(b.handle)
			b.handle = nil
		}
		b.current = nil
		return nil
	}
	cp := *b.current
	return &cp
}
