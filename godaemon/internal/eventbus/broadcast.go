package eventbus

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

const Capacity = 1024

var (
	ErrEmpty  = errors.New("eventbus: no event pending")
	ErrClosed = errors.New("eventbus: receiver closed")
)

type LaggedError struct{ Missed uint64 }

func (e *LaggedError) Error() string {
	return fmt.Sprintf("eventbus: receiver lagged, %d events dropped", e.Missed)
}

type slot[T any] struct {
	v      T
	unread int
}

type broadcast[T any] struct {
	mu   *sync.Mutex
	buf  []slot[T]
	next uint64
	subs int
	wake chan struct{}
}

func newBroadcast[T any](mu *sync.Mutex) broadcast[T] {
	return broadcast[T]{mu: mu, buf: make([]slot[T], Capacity)}
}

func (b *broadcast[T]) sendLocked(v T) {
	if b.subs == 0 {
		return
	}
	b.buf[b.next%Capacity] = slot[T]{v: v, unread: b.subs}
	b.next++
	if b.wake != nil {
		close(b.wake)
		b.wake = nil
	}
}

func (b *broadcast[T]) subscribe() *Receiver[T] {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs++
	return &Receiver[T]{b: b, cursor: b.next}
}

func (b *broadcast[T]) receivers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subs
}

func (b *broadcast[T]) takeLocked(pos uint64) T {
	s := &b.buf[pos%Capacity]
	v := s.v
	s.unread--
	if s.unread == 0 {
		var zero T
		s.v = zero
	}
	return v
}

type Receiver[T any] struct {
	b      *broadcast[T]
	cursor uint64
	closed bool
}

func (r *Receiver[T]) Poll() (T, <-chan struct{}, error) {
	var zero T
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	if r.closed {
		return zero, nil, ErrClosed
	}
	if behind := r.b.next - r.cursor; behind > Capacity {
		r.cursor = r.b.next - Capacity
		return zero, nil, &LaggedError{Missed: behind - Capacity}
	}
	if r.cursor == r.b.next {
		if r.b.wake == nil {
			r.b.wake = make(chan struct{})
		}
		return zero, r.b.wake, ErrEmpty
	}
	v := r.b.takeLocked(r.cursor)
	r.cursor++
	return v, nil, nil
}

func (r *Receiver[T]) Recv(ctx context.Context) (T, error) {
	for {
		v, wake, err := r.Poll()
		if !errors.Is(err, ErrEmpty) {
			return v, err
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return v, ctx.Err()
		}
	}
}

func (r *Receiver[T]) Close() {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	r.b.subs--
	oldest := r.b.next - min(r.b.next, Capacity)
	for pos := max(r.cursor, oldest); pos < r.b.next; pos++ {
		r.b.takeLocked(pos)
	}
}
