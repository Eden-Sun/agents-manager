package ports

import (
	"context"
	"time"
)

type MonoTime int64

type Timer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

type Clock interface {
	ModeMarker
	Now() time.Time
	NowUnixMS() UnixMillis
	MonoNow() MonoTime
	Since(t MonoTime) time.Duration
	Sleep(ctx context.Context, d time.Duration) error
	After(d time.Duration) <-chan time.Time
	NewTimer(d time.Duration) Timer
}
