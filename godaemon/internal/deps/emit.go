package deps

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
)

type Emitter struct {
	Local func(ctx context.Context, kind string, payload any) error
}

var configuredEmitter atomic.Pointer[Emitter]

func SetEmitter(e *Emitter) {
	configuredEmitter.Store(e)
}

func CanEmit() bool {
	return configuredEmitter.Load() != nil
}

func (e *Emitter) Emit(ctx context.Context, kind string, payload any) error {
	if e.Local != nil {
		return e.Local(ctx, kind, payload)
	}
	return errors.New("emit: no local sink")
}

func EmitAfterCommit(kind string, payload any) func() {
	e := configuredEmitter.Load()
	return func() {
		if e == nil {
			slog.Warn("WS emit skipped: no emitter configured", "kind", kind)
			return
		}
		if err := e.Emit(context.Background(), kind, payload); err != nil {
			slog.Warn("WS emit failed; the DB commit stands", "kind", kind, "error", err)
		}
	}
}
