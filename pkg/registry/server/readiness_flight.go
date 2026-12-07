package server

import (
	"context"
	"errors"
	"log"
	"sync"
)

// errProbeDeadline is the result of a §13.9 probe that has not answered
// by the request's deadline.
var errProbeDeadline = errors.New("readiness probe: no answer before the deadline")

// flight runs at most one call of a readiness probe, or of the lag read,
// at a time. A dependency that accepts connections and never answers can
// hold a call past its context: lib/pq, for one, ignores the context
// during its connection handshake. Without this guard every /readyz
// request would leave one more blocked goroutine and open socket behind
// for as long as the outage lasts; with it, a dependency holds at most one.
//
// mu guards cur, the call in flight, which is nil while none is.
type flight[T any] struct {
	mu  sync.Mutex
	cur *flightCall[T]
}

// flightCall is one run of a probe. done closes after val is set.
type flightCall[T any] struct {
	done chan struct{}
	val  T
}

// do returns the result of fn under the §13.9 probe deadline. When no call
// is in flight it starts one, under its own readyProbeTimeout deadline
// detached from the request's cancellation, so a request that ends early
// does not fail the call other requests share. When a call is in flight,
// for this request or an earlier one, do waits for it until the request's
// deadline and returns onDeadline if it has not finished by then, without
// starting a second call.
func (f *flight[T]) do(parent context.Context, fn func(context.Context) T, onDeadline T) T {
	ctx, cancel := context.WithTimeout(parent, readyProbeTimeout)
	defer cancel()
	c := f.join(parent, fn, onDeadline)
	select {
	case <-c.done:
		return c.val
	case <-ctx.Done():
		return onDeadline
	}
}

// join returns the call in flight, starting one when none is. A call
// whose fn panics records onFailure as its result, because the call runs
// outside the handler goroutine whose panic net/http would recover, and an
// unrecovered panic there would end the process.
func (f *flight[T]) join(parent context.Context, fn func(context.Context) T, onFailure T) *flightCall[T] {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cur != nil {
		return f.cur
	}
	c := &flightCall[T]{done: make(chan struct{})}
	f.cur = c
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), readyProbeTimeout)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				// The panic value can carry a DSN or a credential from the
				// dependency's client, so the log names only its type.
				log.Printf("readiness: a probe panicked (%T); it counts as failed", r)
				c.val = onFailure
			}
			f.mu.Lock()
			f.cur = nil
			f.mu.Unlock()
			close(c.done)
		}()
		c.val = fn(ctx)
	}()
	return c
}
