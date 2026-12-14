package tg

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

// ErrNotReady is returned by Lazy before the real client has been Set.
var ErrNotReady = errors.New("telegram client not ready")

// Lazy is a Client whose real implementation is installed later with Set, so
// the process can start (and serve /healthz) while Telegram is unreachable or
// the token is rejected.
type Lazy struct {
	inner   atomic.Pointer[Client]
	setOnce sync.Once
	set     chan struct{} // closed by the first Set
}

var _ Client = (*Lazy)(nil)

func NewLazy() *Lazy { return &Lazy{set: make(chan struct{})} }

// Set installs the real client. Only the first call has an effect.
func (l *Lazy) Set(c Client) {
	l.setOnce.Do(func() {
		l.inner.Store(&c)
		close(l.set)
	})
}

// Ready reports whether Set has been called.
func (l *Lazy) Ready() bool { return l.inner.Load() != nil }

func (l *Lazy) get() (Client, error) {
	p := l.inner.Load()
	if p == nil {
		return nil, ErrNotReady
	}
	return *p, nil
}

func (l *Lazy) Send(ctx context.Context, m Msg) (int, error) {
	c, err := l.get()
	if err != nil {
		return 0, err
	}
	return c.Send(ctx, m)
}

func (l *Lazy) Edit(ctx context.Context, msgID int, html string, kb Keyboard) error {
	c, err := l.get()
	if err != nil {
		return err
	}
	return c.Edit(ctx, msgID, html, kb)
}

func (l *Lazy) AnswerCallback(ctx context.Context, id, text string) error {
	c, err := l.get()
	if err != nil {
		return err
	}
	return c.AnswerCallback(ctx, id, text)
}

// Updates returns a channel immediately. Once Set is called it forwards the
// inner client's updates; it closes when the inner channel closes or ctx ends.
func (l *Lazy) Updates(ctx context.Context) <-chan Update {
	out := make(chan Update)
	go func() {
		defer close(out)
		select {
		case <-l.set:
		case <-ctx.Done():
			return
		}
		c, _ := l.get()
		in := c.Updates(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case u, ok := <-in:
				if !ok {
					return
				}
				select {
				case out <- u:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out
}
