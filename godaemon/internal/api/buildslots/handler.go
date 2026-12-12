package buildslots

import (
	"net/http"
	"os"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
)

const group = "build"

func init() {
	deps.RouteGroup("/api/build-slots", group, deps.UserOnly, http.HandlerFunc(getStatus))
}

var probe buildcounts.Probe = buildcounts.ShadowProbe

var configured atomic.Pointer[buildcounts.Snapshotter]

func Configure(s *buildcounts.Snapshotter) {
	configured.Store(s)
}

func Reset() {
	configured.Store(nil)
}

func Current() *buildcounts.Snapshotter {
	return configured.Load()
}

func getStatus(w http.ResponseWriter, r *http.Request) {
	d := deps.Current()
	if d == nil {
		deps.Proxy(w, r)
		return
	}
	s := configured.Load()
	if s == nil {
		store, err := db.NewCoreStore(d.DB)
		if err != nil {
			deps.Proxy(w, r)
			return
		}
		home, hasHome := os.LookupEnv("HOME")
		s = buildcounts.NewShadow(store, d.DataDir, config.PathIn(d.DataDir), home, hasHome)
		s.Probe = probe
	}
	v, err := s.Snapshot(r.Context())
	if err != nil {
		apierr.Upstream(err).Write(w)
		return
	}
	apierr.JSON(w, http.StatusOK, v)
}
