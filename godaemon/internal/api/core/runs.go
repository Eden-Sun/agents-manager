package core

import (
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const Group = "core"

type Runtime struct {
	Mode   ports.Mode
	Store  *db.CoreStore
	Tasks  ports.BgTasks
	Locks  ports.BotLock
	Emit   func(kind string, payload map[string]any)
	Config ConfigWriter
	Views  Views
	Port   uint16
	Relay  *relay.Deps

	RefuseHandedOff HandedOffRefuser

	BotsRuntime
	LifeRuntime
	ProjRuntime
}

var runtime atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("api/core: missing dependency")

func Configure(rt Runtime) error {
	if rt.Store == nil || rt.Tasks == nil || !rt.BotsRuntime.ready() || !rt.LifeRuntime.ready() {
		return ErrMissingDeps
	}
	runtime.Store(&rt)
	return nil
}

func reset() { runtime.Store(nil) }

func ready(h func(http.ResponseWriter, *http.Request, *Runtime)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := runtime.Load()
		if rt == nil {
			deps.NotWired(w, r)
			return
		}
		h(w, r, rt)
	})
}
