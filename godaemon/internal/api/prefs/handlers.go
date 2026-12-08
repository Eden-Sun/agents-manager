package prefs

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const (
	localHost          = "local"
	defaultAccount     = "@default"
	agyDefaultIdentity = "ag0"
	timestampLayout    = "2006-01-02T15:04:05.000Z"
)

var cliKinds = []string{"claude", "codex", "grok", "agy"}

type input struct {
	kind string
	flag bool
	host *string
}

type change struct {
	query   string
	args    []any
	event   string
	payload map[string]any
}

type endpoint struct {
	param    string
	flagKey  string
	wantKind bool
	plan     func(value string, in input, host, now string) (change, *apierr.Error)
}

func init() {
	for pattern, ep := range map[string]endpoint{
		"/api/identities/{name}/disabled":      {param: "name", flagKey: "disabled", wantKind: true, plan: identityDisabled},
		"/api/identities/{name}/agy-kickstart": {param: "name", flagKey: "enabled", plan: agyKickstart},
		"/api/kinds/{kind}/disabled":           {param: "kind", flagKey: "disabled", plan: kindDisabled},
	} {
		deps.RouteWrite(http.MethodPut, pattern, "prefs", deps.UserAndProxiedBot, ep)
	}
}

func (ep endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	value := r.PathValue(ep.param)
	if !deps.CanEmit() || !utf8.ValidString(value) {
		deps.Proxy(w, r)
		return
	}
	var in input
	fields := map[string]axumjson.Field{ep.flagKey: {Dst: &in.flag, Required: true}, "host": {Dst: &in.host}}
	if ep.wantKind {
		fields["kind"] = axumjson.Field{Dst: &in.kind, Required: true}
	}
	if !axumjson.Decode(r, fields) {
		deps.Proxy(w, r)
		return
	}
	rw, err := db.SharedRW(deps.Current().DataDir)
	if err != nil {
		slog.Warn("prefs 寫入池開不起來，轉給 Rust", "error", err)
		deps.Proxy(w, r)
		return
	}
	host := localHost
	if in.host != nil {
		if h := strings.TrimSpace(*in.host); h != "" {
			host = h
		}
	}
	c, e := ep.plan(value, in, host, time.Now().UTC().Format(timestampLayout))
	if e != nil {
		e.Write(w)
		return
	}
	if err := c.commit(r.Context(), rw); err != nil {
		apierr.FromWrite(err).Write(w)
		return
	}
	apierr.JSON(w, http.StatusOK, c.payload)
}

func (c change) commit(ctx context.Context, rw *sql.DB) error {
	emit := deps.EmitAfterCommit(c.event, c.payload)
	return db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, c.query, c.args...)
		return err
	}, func(context.Context) error {
		emit()
		return nil
	})
}

func bad(message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": message}}
}

func identityDisabled(name string, in input, host, now string) (change, *apierr.Error) {
	if !slices.Contains(cliKinds, in.kind) {
		return change{}, bad("kind must be one of claude | codex | grok | agy")
	}
	identity := strings.TrimSpace(name)
	if identity == "" {
		return change{}, bad("identity is empty")
	}
	return change{
		query: `INSERT INTO identity_prefs (host, kind, identity, disabled, updated_at) VALUES (?,?,?,?,?)
			ON CONFLICT(host, kind, identity) DO UPDATE SET disabled = excluded.disabled, updated_at = excluded.updated_at`,
		args:    []any{host, in.kind, identity, in.flag, now},
		event:   "identity_prefs_changed",
		payload: map[string]any{"host": host, "kind": in.kind, "identity": name, "disabled": in.flag},
	}, nil
}

func agyKickstart(name string, in input, host, now string) (change, *apierr.Error) {
	identity := strings.TrimSpace(name)
	if identity == defaultAccount {
		identity = agyDefaultIdentity
	}
	if identity == "" {
		return change{}, bad("identity is empty")
	}
	return change{
		query: `INSERT INTO identity_prefs (host, kind, identity, disabled, agy_kickstart_disabled, updated_at) VALUES (?, 'agy', ?, 0, ?, ?)
			ON CONFLICT(host, kind, identity) DO UPDATE SET agy_kickstart_disabled = excluded.agy_kickstart_disabled, updated_at = excluded.updated_at`,
		args:    []any{host, identity, !in.flag, now},
		event:   "agy_kickstart_prefs_changed",
		payload: map[string]any{"host": host, "identity": identity, "enabled": in.flag},
	}, nil
}

func kindDisabled(kind string, in input, host, now string) (change, *apierr.Error) {
	if !slices.Contains(cliKinds, kind) {
		return change{}, bad("kind must be claude | codex | grok | agy")
	}
	return change{
		query: `INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES (?,?,?,?)
			ON CONFLICT(host, kind) DO UPDATE SET disabled = excluded.disabled, updated_at = excluded.updated_at`,
		args:    []any{host, kind, in.flag, now},
		event:   "kind_prefs_changed",
		payload: map[string]any{"host": host, "kind": kind, "disabled": in.flag},
	}, nil
}
