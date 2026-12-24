package supapi

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type Responder interface {
	EnsureEnv(ctx context.Context, identity, model, effort *string) (botID string, deployed any, err error)
	StartRequested(ctx context.Context) error
	Stop(ctx context.Context) error
	StatusJSON(ctx context.Context) (map[string]any, error)
	PersonaBody() string
	EffectivePersona(ctx context.Context) (string, error)
	SetPersona(ctx context.Context, text string, expected *int64) (int64, error)
	ApplyPersona(ctx context.Context, text string) error
}

type responderSetupIn struct {
	Identity *string `json:"identity"`
	Model    *string `json:"model"`
	Effort   *string `json:"effort"`
}

func init() {
	deps.RouteGroup("/api/supervisor/responder", group, deps.UserAndBot, serve(getResponder))
	deps.RouteGroup("/api/supervisor/responder/persona", group, deps.UserAndBot, serve(getResponderPersona))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/responder/setup", group, deps.UserAndBot, serve(postResponderSetup))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/responder/start", group, deps.UserAndBot, serve(postResponderStart))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/responder/stop", group, deps.UserAndBot, serve(postResponderStop))
	deps.RouteWrite(http.MethodPut, "/api/supervisor/responder/persona", group, deps.UserAndBot, serve(putResponderPersona))
}

func getResponder(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Responder == nil {
		return nil, notWired("responder")
	}
	return rt.Responder.StatusJSON(ctx)
}

func postResponderSetup(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Responder == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("responder setup")
	}
	var b responderSetupIn
	if _, err := decodeOptional(r, &b); err != nil {
		return nil, err
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	botID, deployed, err := rt.Responder.EnsureEnv(ctx, b.Identity, b.Model, b.Effort)
	if err != nil {
		return nil, err
	}
	rt.Emit("supervisor_changed", map[string]any{"responder_bot_id": botID})
	out, err := rt.Responder.StatusJSON(ctx)
	if err != nil {
		return nil, err
	}
	out["deployed"] = deployed
	return out, nil
}

func postResponderStart(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Responder == nil || rt.Lock == nil {
		return nil, notWired("responder start")
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rt.Responder.StartRequested(ctx); err != nil {
		return nil, err
	}
	return rt.Responder.StatusJSON(ctx)
}

func postResponderStop(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Responder == nil || rt.Lock == nil {
		return nil, notWired("responder stop")
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rt.Responder.Stop(ctx); err != nil {
		return nil, err
	}
	return rt.Responder.StatusJSON(ctx)
}

func getResponderPersona(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Responder == nil {
		return nil, notWired("responder persona")
	}
	text, err := rt.Responder.EffectivePersona(ctx)
	if err != nil {
		return nil, err
	}
	row, err := store.GetRole(ctx, rt.Store, store.RoleResponder)
	if err != nil {
		return nil, up(err)
	}
	embedded := rt.Responder.PersonaBody()
	embeddedHash := persona.Hash(embedded)
	storedHash := persona.Hash(text)
	if row.PersonaHash != nil {
		storedHash = *row.PersonaHash
	}
	var runStarted *string
	if row.BotID != nil {
		var run *db.Run
		if err := rt.Store.Read(func(q db.CoreConn) error {
			var err error
			run, err = db.ActiveRun(ctx, q, *row.BotID)
			return err
		}); err != nil {
			return nil, up(err)
		}
		if run != nil {
			runStarted = &run.StartedAt
		}
	}
	loaded := policy.LoadedState(runStarted, row.PersonaUpdatedAt)
	return map[string]any{
		"role": store.RoleResponder.AsStr(),
		"stored": map[string]any{
			"version":     row.PersonaVersion,
			"hash":        strOrNil(row.PersonaHash),
			"source":      strOrNil(row.PersonaSource),
			"updated_at":  strOrNil(row.PersonaUpdatedAt),
			"seeded_from": strOrNil(row.PersonaSeedHash),
			"length":      utf8.RuneCountInString(text),
			"text":        text,
		},
		"embedded":          map[string]any{"hash": embeddedHash, "length": utf8.RuneCountInString(embedded)},
		"loaded":            map[string]any{"status": loaded.AsStr(), "run_started_at": strOrNil(runStarted)},
		"upgrade_available": policy.UpgradeAvailable(storedHash, row.PersonaSeedHash, embeddedHash),
		"needs_restart":     loaded.NeedsRestart(),
	}, nil
}

func putResponderPersona(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Responder == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("responder persona")
	}
	var b personaIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	actor, err := personaActor(ctx, rt, r)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(b.Text)
	if text == "" {
		return nil, bad("persona text must not be empty")
	}
	version, err := storeResponderPersona(ctx, rt, actor, text, b.ExpectedVersion)
	if err != nil {
		return nil, err
	}
	rt.Emit("supervisor_changed", map[string]any{"responder_persona_version": version})
	return getResponderPersona(ctx, rt, r)
}

func storeResponderPersona(ctx context.Context, rt *Runtime, actor, text string, expected *int64) (int64, error) {
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return 0, err
	}
	defer unlock()
	row, err := store.GetRole(ctx, rt.Store, store.RoleResponder)
	if err != nil {
		return 0, up(err)
	}
	version, err := rt.Responder.SetPersona(ctx, text, expected)
	if err != nil {
		return 0, err
	}
	if row.PersonaText == nil || *row.PersonaText != text {
		notePersonaChange(ctx, rt, actor, row.PersonaText, text, version, "responder_api")
	}
	if err := rt.Responder.ApplyPersona(ctx, text); err != nil {
		return 0, conflict("persona stored but projection sync is incomplete; retry the same text to repair", map[string]any{
			"reason": "persona_sync_incomplete", "stored": true, "version": version, "sync_error": ports.LcDebug(err),
		})
	}
	return version, nil
}
