package schedules

import (
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

type wired struct {
	api  *schedules.API
	host *schedules.LiveHost
}

var current atomic.Pointer[wired]

func Configure(store *db.CoreStore, runner *schedules.Runner, host *schedules.LiveHost) {
	if store == nil || runner == nil || host == nil {
		current.Store(nil)
		return
	}
	current.Store(&wired{api: schedules.NewAPI(store, runner, host), host: host})
}

func Reset() { current.Store(nil) }

func ConfiguredHost() schedules.Host {
	if w := current.Load(); w != nil {
		return w.host
	}
	return nil
}
