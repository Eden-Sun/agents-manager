package buildslots

import (
	"context"
	"database/sql"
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

type formalStore struct{ rw *sql.DB }

func (s formalStore) Read(fn func(q db.CoreConn) error) error { return fn(s.rw) }

func (s formalStore) Write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return db.WithWriteTx(ctx, s.rw, func(tx *sql.Tx) error { return fn(tx) })
}

var openStore = func(dataDir string) (buildcounts.Store, error) {
	rw, err := db.SharedRW(dataDir)
	if err != nil {
		return nil, err
	}
	return formalStore{rw}, nil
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
		slog.Warn("建置名額寫入池開不起來，轉給 Rust", "error", err)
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
