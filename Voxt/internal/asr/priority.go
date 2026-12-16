package asr

import (
	"context"
	"errors"
	"sync"
)

// ErrBusy: the user's own dictation or meeting has the speech models, so
// another app's use of them did not start or was stopped.
var ErrBusy = errors.New("asr: the user is using speech recognition")

// Priority decides whose use of the speech models goes first: the user's
// own, always. A use is the user's unless its context says it yields
// (Yielding). A yielding use does not start while the user has one, and
// is cancelled when the user starts one. Goroutine-safe; never blocks.
type Priority struct {
	mu       sync.Mutex
	users    int
	yielding map[*yielding]int // uses by request
}

type yielding struct{ cancel context.CancelCauseFunc }

type yieldingKey struct{}

// Yielding marks the uses made with the context it returns as ones that
// give way to the user's: another app's. When the user starts one, the
// context ends with the cause ErrBusy. Call cancel when done.
func Yielding(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	return context.WithValue(ctx, yieldingKey{}, &yielding{cancel}), func() { cancel(nil) }
}

// Yields reports whether ctx is a Yielding one's.
func Yields(ctx context.Context) bool {
	_, ok := ctx.Value(yieldingKey{}).(*yielding)
	return ok
}

// Start begins a use: the user's, which cancels every yielding one, or a
// yielding one's, as ctx says; that fails with ErrBusy while the user has
// one. Call end (once or more) when the use ends.
func (p *Priority) Start(ctx context.Context) (end func(), err error) {
	y, ok := ctx.Value(yieldingKey{}).(*yielding)
	if !ok {
		return p.StartUser(), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.users > 0 {
		return nil, ErrBusy
	}
	if p.yielding == nil {
		p.yielding = map[*yielding]int{}
	}
	p.yielding[y]++
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.yielding[y]--; p.yielding[y] <= 0 {
			delete(p.yielding, y)
		}
	}), nil
}

// StartUser begins a use of the user's, also one that has no model yet (a
// recording that is recognised when it stops).
func (p *Priority) StartUser() (end func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users++
	for y := range p.yielding {
		y.cancel(ErrBusy)
	}
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.users--
	})
}

// Taken reports whether the user has a use now.
func (p *Priority) Taken() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.users > 0
}
