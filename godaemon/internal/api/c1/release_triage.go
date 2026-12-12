package c1

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func getReleaseTriage(w http.ResponseWriter, r *http.Request) {
	st := deps.Current()
	p, _ := auth.FromContext(r.Context())
	q := r.URL.Query()
	ctx := r.Context()

	var kind *string
	if v := q.Get("kind"); v != "" {
		kind = &v
	}
	var version *string
	if raw := q.Get("version"); q.Has("version") {
		v := raw
		if vs, ok := triageledger.VersionString(raw); ok {
			v = vs
		}
		if v != "" {
			version = &v
		}
	}

	rows, err := triageledger.List(ctx, st.DB, kind, version)
	if err != nil {
		deps.Proxy(w, r)
		return
	}

	if caller, ok := p.CallerBot(); ok {
		all, decided := false, true
		if p.Kind == auth.Bot {
			all, decided, err = triageledger.SeesAll(ctx, st.DB, caller)
		}
		if err != nil || !decided {
			deps.Proxy(w, r)
			return
		}
		if !all {
			mine := make([]triageledger.Row, 0, len(rows))
			for _, row := range rows {
				if row.Status != "dispatched" || row.AssignedBotID == nil {
					continue
				}
				ours, err := triageledger.BotWithin(ctx, st.DB, caller, *row.AssignedBotID)
				if err != nil {
					deps.Proxy(w, r)
					return
				}
				if ours {
					mine = append(mine, row)
				}
			}
			rows = mine
		}
	}

	cfg, err := config.Load(st.DataDir)
	if err != nil {
		deps.Proxy(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"publish_enabled": cfg.ReleaseTriage.Publish,
		"repo":            cfg.ReleaseTriage.Repo,
		"rows":            rows,
	})
}
