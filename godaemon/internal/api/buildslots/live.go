package buildslots

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
)

var liveStore *db.CoreStore

func UseLiveStore(s *db.CoreStore) { liveStore = s }

func ResetLiveStore() { liveStore = nil }

func coreStore(d *deps.Deps) (*db.CoreStore, error) {
	if d.Live && liveStore != nil {
		return liveStore, nil
	}
	return db.NewCoreStore(d.DB)
}

func probeFor(d *deps.Deps) buildcounts.Probe {
	if d.Live {
		return buildcounts.SSHProbe
	}
	return probe
}
