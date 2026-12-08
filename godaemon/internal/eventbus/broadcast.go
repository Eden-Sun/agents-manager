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

type broadcast[T any] struct {
	mu   *sync.Mutex
	buf  []T
	next uint64
	subs int
	wake chan struct{}
}

func newBroadcast[T any](mu *sync.Mutex) broadcast[T] {
	return broadcast[T]{mu: mu, buf: make([]T, Capacity)}
}

func (b *broadcast[T]) sendLocked(v T) {
	if b.subs == 0 {
		return
	}
	b.buf[b.next%Capacity] = v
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
	v := r.b.buf[r.cursor%Capacity]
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
	if r.b.subs == 0 {
		clear(r.b.buf)
	}
}
