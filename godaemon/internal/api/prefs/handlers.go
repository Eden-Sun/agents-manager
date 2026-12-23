package prefs

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const (
	localHost          = "local"
	defaultAccount     = "@default"
	agyDefaultIdentity = "ag0"
)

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
	param string
	read  func(w http.ResponseWriter, r *http.Request) (input, bool)
	plan  func(value string, in input, host, now string) (change, *apierr.Error)
}

type disableIn struct {
	_        struct{} `serde:"DisableIn"`
	Kind     string   `json:"kind"`
	Disabled bool     `json:"disabled"`
	Host     *string  `json:"host" serde:"default"`
}

type agyKickstartIn struct {
	_       struct{} `serde:"AgyKickstartIn"`
	Host    *string  `json:"host" serde:"default"`
	Enabled bool     `json:"enabled"`
}

type kindDisableIn struct {
	_        struct{} `serde:"KindDisableIn"`
	Host     *string  `json:"host"`
	Disabled bool     `json:"disabled"`
}

func readDisable(w http.ResponseWriter, r *http.Request) (input, bool) {
	var b disableIn
	ok := axumbody.Read(w, r, &b)
	return input{kind: b.Kind, flag: b.Disabled, host: b.Host}, ok
}

func readKickstart(w http.ResponseWriter, r *http.Request) (input, bool) {
	var b agyKickstartIn
	ok := axumbody.Read(w, r, &b)
	return input{flag: b.Enabled, host: b.Host}, ok
}

func readKindDisable(w http.ResponseWriter, r *http.Request) (input, bool) {
	var b kindDisableIn
	ok := axumbody.Read(w, r, &b)
	return input{flag: b.Disabled, host: b.Host}, ok
}

func init() {
	deps.Route("/api/identity-prefs", deps.UserAndBot, http.HandlerFunc(identityPrefs))
	deps.Route("/api/kind-prefs", deps.UserAndBot, http.HandlerFunc(kindPrefs))
	for pattern, ep := range map[string]endpoint{
		"/api/identities/{name}/disabled":      {param: "name", read: readDisable, plan: identityDisabled},
		"/api/identities/{name}/agy-kickstart": {param: "name", read: readKickstart, plan: agyKickstart},
		"/api/kinds/{kind}/disabled":           {param: "kind", read: readKindDisable, plan: kindDisabled},
	} {
		deps.RouteWrite(http.MethodPut, pattern, "prefs", deps.UserAndProxiedBot, ep)
	}
}

func (ep endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !deps.CanEmit() {
		deps.NotWired(w, r)
		return
	}
	if !axumbody.Path(w, r, ep.param) {
		return
	}
	in, ok := ep.read(w, r)
	if !ok {
		return
	}
	rw, err := db.SharedRW(deps.Current().DataDir)
	if err != nil {
		slog.Warn("prefs 寫入池開不起來", "error", err)
		deps.Fail(w, r, err)
		return
	}
	host := localHost
	if in.host != nil {
		if h := strings.TrimSpace(*in.host); h != "" {
			host = h
		}
	}
	c, e := ep.plan(r.PathValue(ep.param), in, host, db.Now())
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
	if !slices.Contains(config.CLIKinds, in.kind) {
		return change{}, bad("kind must be one of claude | codex | grok | agy | muse")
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
	if !slices.Contains(config.CLIKinds, kind) {
		return change{}, bad("kind must be claude | codex | grok | agy | muse")
	}
	return change{
		query: `INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES (?,?,?,?)
			ON CONFLICT(host, kind) DO UPDATE SET disabled = excluded.disabled, updated_at = excluded.updated_at`,
		args:    []any{host, kind, in.flag, now},
		event:   "kind_prefs_changed",
		payload: map[string]any{"host": host, "kind": kind, "disabled": in.flag},
	}, nil
}
