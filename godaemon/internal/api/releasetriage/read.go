package releasetriage

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func getReleaseTriage(w http.ResponseWriter, r *http.Request) {
	var kindPtr, versionPtr *string
	if !axumbody.Query(w, r, axumjson.Option("kind", &kindPtr), axumjson.Option("version", &versionPtr)) {
		return
	}
	st := deps.Current()
	p, _ := auth.FromContext(r.Context())
	ctx := r.Context()

	var kind *string
	if kindPtr != nil && *kindPtr != "" {
		kind = kindPtr
	}
	var version *string
	if versionPtr != nil {
		v := *versionPtr
		if vs, ok := triageledger.VersionString(v); ok {
			v = vs
		}
		if v != "" {
			version = &v
		}
	}

	rows, err := triageledger.List(ctx, st.DB, kind, version)
	if err != nil {
		deps.Fail(w, r, err)
		return
	}

	if caller, ok := p.CallerBot(); ok {
		all, decided := false, true
		if p.Kind == auth.Bot {
			all, decided, err = triageledger.SeesAll(ctx, st.DB, caller)
		}
		if err != nil {
			deps.Fail(w, r, err)
			return
		}
		if !decided {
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
					deps.Fail(w, r, err)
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
		deps.Fail(w, r, err)
		return
	}
	httpx.EncodeJSON(w, http.StatusOK, map[string]any{
		"publish_enabled": cfg.ReleaseTriage.Publish,
		"repo":            cfg.ReleaseTriage.Repo,
		"rows":            rows,
	})
}
