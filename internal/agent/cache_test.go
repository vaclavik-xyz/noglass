package agent

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A client that gives up must not cut the collection short: the collection
// finishes on the base context and its complete result serves the next call.
func TestSWRCacheCollectionOutlivesRequest(t *testing.T) {
	var c swrCache[int]
	release := make(chan struct{})
	collect := func(ctx context.Context) int {
		select {
		case <-release:
			return 42
		case <-ctx.Done():
			return -1 // partial
		}
	}

	reqCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, ok := c.get(reqCtx, context.Background(), time.Minute, time.Minute, collect); ok {
		t.Fatal("no value may be returned before the first collection finishes")
	}
	close(release)

	v, ok := c.get(context.Background(), context.Background(), time.Minute, time.Minute, collect)
	if !ok || v != 42 {
		t.Fatalf("got %d, %v; want the complete value 42", v, ok)
	}
}

// A collection cut short by its own timeout is partial and must not be cached.
func TestSWRCacheDropsTimedOutCollection(t *testing.T) {
	var c swrCache[int]
	slow := func(ctx context.Context) int { <-ctx.Done(); return -1 }
	if _, ok := c.get(context.Background(), context.Background(), time.Minute, 10*time.Millisecond, slow); ok {
		t.Fatal("a timed-out collection must not produce a value")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.val != nil {
		t.Fatalf("partial value cached: %d", *c.val)
	}
}

// Once a value exists, a stale one is returned at once and refreshed in the
// background by a single collection shared by concurrent callers.
func TestSWRCacheServesStaleAndRefreshesOnce(t *testing.T) {
	var c swrCache[int]
	var calls atomic.Int32
	gate := make(chan struct{})
	collect := func(ctx context.Context) int {
		n := calls.Add(1)
		if n > 1 {
			<-gate
		}
		return int(n)
	}
	if v, _ := c.get(context.Background(), context.Background(), time.Minute, time.Minute, collect); v != 1 {
		t.Fatalf("first value = %d", v)
	}

	for i := 0; i < 5; i++ { // maxAge 0: always stale
		start := time.Now()
		v, ok := c.get(context.Background(), context.Background(), 0, time.Minute, collect)
		if !ok || v != 1 || time.Since(start) > 100*time.Millisecond {
			t.Fatalf("stale call %d: got %d, %v after %v; want old value 1 at once", i, v, ok, time.Since(start))
		}
	}
	close(gate)
	waitFor(t, func() bool { v, _ := c.get(context.Background(), context.Background(), time.Minute, time.Minute, collect); return v == 2 })
	if n := calls.Load(); n != 2 {
		t.Fatalf("collections = %d; concurrent stale reads must share one refresh", n)
	}
}

// A collection that started before invalidate holds pre-action state: it may
// replace the value but must not mark it fresh.
func TestSWRCacheInvalidateDuringCollection(t *testing.T) {
	var c swrCache[int]
	gate := make(chan struct{})
	var calls atomic.Int32
	collect := func(ctx context.Context) int {
		n := calls.Add(1)
		if n == 1 {
			<-gate
		}
		return int(n)
	}
	c.refresh(context.Background(), time.Minute, collect)
	c.invalidate()
	close(gate)
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.val != nil && c.inflight == nil })

	c.mu.Lock()
	fresh := !c.at.IsZero()
	c.mu.Unlock()
	if fresh {
		t.Fatal("pre-invalidate collection was marked fresh")
	}
	// The next read returns the stale value and collects again.
	c.get(context.Background(), context.Background(), time.Minute, time.Minute, collect)
	waitFor(t, func() bool { return calls.Load() == 2 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
