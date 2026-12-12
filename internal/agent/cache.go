package agent

import (
	"context"
	"sync"
	"time"
)

// swrCache is a stale-while-revalidate cache for one expensive read-only
// value (the status snapshot, the doctor report).
//
// Collecting a snapshot runs dozens of commands and takes several seconds
// (`diskutil info disk0` alone ~5 s on an M4 MacBook Pro), longer than the
// fleet client's 2.5 s probe timeout. When collection ran on the request
// context, a client that gave up cancelled the commands half way, and the
// half-empty result (no battery, no hardware identity) was cached and served
// to the next poll. So collection never runs on a request context: it runs on
// the server's context with its own timeout, only complete results are kept,
// concurrent requests share one collection, and a stale value is returned at
// once while a refresh runs in the background. Callers can tell the age from
// the value's own timestamp.
type swrCache[T any] struct {
	mu       sync.Mutex
	val      *T
	at       time.Time // zero = stale (never fresh, or invalidated)
	gen      uint64    // bumped by invalidate
	inflight chan struct{}
}

// get returns a value no older than maxAge if there is one; otherwise the
// stale value (and starts a refresh); otherwise it waits for the first
// collection until reqCtx ends. ok is false only when no value exists yet.
func (c *swrCache[T]) get(reqCtx, baseCtx context.Context, maxAge, timeout time.Duration, collect func(context.Context) T) (T, bool) {
	c.mu.Lock()
	if c.val != nil && !c.at.IsZero() && time.Since(c.at) < maxAge {
		v := *c.val
		c.mu.Unlock()
		return v, true
	}
	done := c.startLocked(baseCtx, timeout, collect)
	if c.val != nil {
		v := *c.val
		c.mu.Unlock()
		return v, true
	}
	c.mu.Unlock()

	select {
	case <-done:
	case <-reqCtx.Done():
		var zero T
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.val == nil {
		var zero T
		return zero, false
	}
	return *c.val, true
}

// refresh starts a background collection unless one is already running.
func (c *swrCache[T]) refresh(baseCtx context.Context, timeout time.Duration, collect func(context.Context) T) {
	c.mu.Lock()
	c.startLocked(baseCtx, timeout, collect)
	c.mu.Unlock()
}

// invalidate marks the value stale after a mutating action. The old value
// is still served until the next collection replaces it, and a collection
// already running when invalidate is called cannot mark its (pre-action)
// result fresh.
func (c *swrCache[T]) invalidate() {
	c.mu.Lock()
	c.gen++
	c.at = time.Time{}
	c.mu.Unlock()
}

func (c *swrCache[T]) startLocked(baseCtx context.Context, timeout time.Duration, collect func(context.Context) T) chan struct{} {
	if c.inflight != nil {
		return c.inflight
	}
	done := make(chan struct{})
	c.inflight = done
	gen := c.gen
	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, timeout)
		v := collect(ctx)
		complete := ctx.Err() == nil // a cut-short collection is partial: drop it
		cancel()

		c.mu.Lock()
		if complete {
			c.val = &v
			if c.gen == gen {
				c.at = time.Now()
			} else {
				c.at = time.Time{}
			}
		}
		c.inflight = nil
		c.mu.Unlock()
		close(done)
	}()
	return done
}
