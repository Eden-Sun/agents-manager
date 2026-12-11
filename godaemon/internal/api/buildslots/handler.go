package buildslots

import (
	"log/slog"
	"net/http"
	"os"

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

var openStore = func(dataDir string) (*db.CoreStore, error) {
	rw, err := db.SharedRW(dataDir)
	if err != nil {
		return nil, err
	}
	return db.NewCoreStore(rw)
}

var probe buildcounts.Probe = buildcounts.SSHProbe

func getStatus(w http.ResponseWriter, r *http.Request) {
	d := deps.Current()
	if d == nil || d.DB == nil {
		deps.Proxy(w, r)
		return
	}
	store, err := openStore(d.DataDir)
	if err != nil {
		slog.Warn("建置名額 shadow 存取失敗，轉給 Rust", "error", err)
		deps.Proxy(w, r)
		return
	}
	s := buildcounts.New(store, d.DataDir, config.PathIn(d.DataDir), os.Getenv("HOME"))
	s.Probe = probe
	v, err := s.Snapshot(r.Context())
	if err != nil {
		apierr.Upstream(err).Write(w)
		return
	}
	apierr.JSON(w, http.StatusOK, v)
}
