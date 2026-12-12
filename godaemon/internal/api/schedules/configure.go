package schedules

import (
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

type wired struct {
	api  *schedules.API
	host *schedules.LiveHost
	base *schedules.BaseService
}

var current atomic.Pointer[wired]

func Configure(store *db.CoreStore, runner *schedules.Runner, host *schedules.LiveHost) {
	ConfigureWithBase(store, runner, host, nil)
}

func ConfigureWithBase(store *db.CoreStore, runner *schedules.Runner, host *schedules.LiveHost, base *schedules.BaseService) {
	if store == nil || runner == nil || host == nil {
		current.Store(nil)
		return
	}
	api := schedules.NewAPI(store, runner, host)
	if base != nil && len(base.Missing()) > 0 {
		base = nil
	}
	if base != nil {
		base.Attach(runner)
		api.SetBase(base)
	}
	current.Store(&wired{api: api, host: host, base: base})
}

func Reset() { current.Store(nil) }

func ConfiguredHost() schedules.Host {
	if w := current.Load(); w != nil {
		return w.host
	}
	return nil
}
