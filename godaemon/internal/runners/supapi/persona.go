package supapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type personaIn struct {
	Text            string `json:"text"`
	ExpectedVersion *int64 `json:"expected_version"`
}

type adoptIn struct {
	Actor  *string `json:"actor"`
	Reason *string `json:"reason"`
}

func getPersona(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Setup == nil {
		return nil, notWired("persona")
	}
	text, err := rt.Setup.EffectivePersona(ctx)
	if err != nil {
		return nil, err
	}
	sup, err := store.GetOrInit(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	embedded := rt.Setup.PersonaBody()
	embeddedHash := persona.Hash(embedded)
	storedHash := persona.Hash(text)
	if sup.PersonaHash != nil {
		storedHash = *sup.PersonaHash
	}
	var runStarted *string
	if sup.BotID != nil {
		var run *db.Run
		if err := rt.Store.Read(func(q db.CoreConn) error {
			var err error
			run, err = db.ActiveRun(ctx, q, *sup.BotID)
			return err
		}); err != nil {
			return nil, up(err)
		}
		if run != nil {
			started := run.StartedAt
			runStarted = &started
		}
	}
	loaded := policy.LoadedState(runStarted, sup.PersonaUpdatedAt)
	return map[string]any{
		"stored": map[string]any{
			"version":     sup.PersonaVersion,
			"hash":        strOrNil(sup.PersonaHash),
			"source":      strOrNil(sup.PersonaSource),
			"updated_at":  strOrNil(sup.PersonaUpdatedAt),
			"seeded_from": strOrNil(sup.PersonaSeedHash),
			"length":      utf8.RuneCountInString(text),
			"text":        text,
		},
		"embedded": map[string]any{"hash": embeddedHash, "length": utf8.RuneCountInString(embedded)},
		"loaded": map[string]any{
			"status":         loaded.AsStr(),
			"run_started_at": strOrNil(runStarted),
			"evidence":       "the daemon passes the persona at start; it cannot observe the live session",
		},
		"upgrade_available": policy.UpgradeAvailable(storedHash, sup.PersonaSeedHash, embeddedHash),
		"needs_restart":     loaded.NeedsRestart(),
	}, nil
}

func personaActor(ctx context.Context, rt *Runtime, r *http.Request) (string, error) {
	id, err := responder.VerifiedBotID(ctx, rt.Store, proofOf(r))
	if err != nil {
		return "", err
	}
	if id == nil {
		return "user", nil
	}
	role, err := store.RoleOfBot(ctx, rt.Store, *id)
	if err != nil {
		return "", up(err)
	}
	if role == nil {
		return "", forbiddenBody(map[string]any{
			"error":   "forbidden",
			"reason":  "role_required",
			"message": "改寫總管人設只有 AGM 角色或沒有 bot 身份的使用者做得到：這顆 bot 證明得了自己，但它不是巡檢也不是協調者",
			"bot_id":  *id,
		})
	}
	return store.SupervisorID + ":" + role.AsStr(), nil
}

func rustLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func notePersonaChange(ctx context.Context, rt *Runtime, actor string, old *string, newText string, version int64, how string) {
	oldLen, oldLines := 0, 0
	var oldHash any
	if old != nil {
		oldLen, oldLines = len(*old), rustLines(*old)
		oldHash = persona.Hash(*old)
	}
	summary := map[string]any{
		"actor":     actor,
		"verified":  actor != "user",
		"how":       how,
		"version":   version,
		"old_hash":  oldHash,
		"new_hash":  persona.Hash(newText),
		"old_bytes": oldLen, "new_bytes": len(newText),
		"old_lines": oldLines, "new_lines": rustLines(newText),
	}
	slog.Info("AGM persona rewritten", "actor", actor, "how", how, "version", version, "old_bytes", oldLen, "new_bytes", len(newText))
	key := fmt.Sprintf("persona:%d:changed", version)
	if how == "responder_api" {
		key = fmt.Sprintf("persona:responder:%d:changed", version)
	}
	if _, _, err := supervisorinbox.PushInbox(ctx, rt.Store, key, "persona_changed", nil, nil, nil, summary); err != nil {
		slog.Warn("persona 換了，但通知寫不進 inbox", "error", err)
	}
}

func putPersona(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Setup == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("persona")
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
	rt.Lock.Lock()
	version, err := func() (int64, error) {
		defer rt.Lock.Unlock()
		sup, err := store.GetOrInit(ctx, rt.Store)
		if err != nil {
			return 0, up(err)
		}
		if b.ExpectedVersion != nil && *b.ExpectedVersion != sup.PersonaVersion && deref(sup.PersonaText) != text {
			return 0, conflict("the persona changed since you read it", map[string]any{
				"reason": "version_mismatch", "expected": *b.ExpectedVersion, "current": sup.PersonaVersion,
			})
		}
		changed := sup.PersonaText == nil || *sup.PersonaText != text
		version := sup.PersonaVersion
		if changed {
			if version, err = store.SetPersona(ctx, rt.Store, text, "api", nil); err != nil {
				return 0, up(err)
			}
			notePersonaChange(ctx, rt, actor, sup.PersonaText, text, version, "api")
		}
		return version, syncPersona(ctx, rt, text, version)
	}()
	if err != nil {
		return nil, err
	}
	rt.Emit("supervisor_changed", map[string]any{"persona_version": version})
	return getPersona(ctx, rt, r)
}

func postPersonaAdopt(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Setup == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("persona")
	}
	var b adoptIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	actor, err := personaActor(ctx, rt, r)
	if err != nil {
		return nil, err
	}
	embedded := rt.Setup.PersonaBody()
	rt.Lock.Lock()
	defer rt.Lock.Unlock()
	sup, err := store.GetOrInit(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	embeddedHash := persona.Hash(embedded)
	if sup.PersonaHash != nil && *sup.PersonaHash == embeddedHash {
		if err := syncPersona(ctx, rt, embedded, sup.PersonaVersion); err != nil {
			return nil, err
		}
		return map[string]any{"changed": false, "reason": "already_identical", "version": sup.PersonaVersion}, nil
	}
	version, err := store.SetPersona(ctx, rt.Store, embedded, "embedded", &embeddedHash)
	if err != nil {
		return nil, up(err)
	}
	notePersonaChange(ctx, rt, actor, sup.PersonaText, embedded, version, "adopt_embedded")
	if err := syncPersona(ctx, rt, embedded, version); err != nil {
		return nil, err
	}
	slog.Info("AGM persona migrated to the embedded version", "version", version, "actor", actor, "reason", deref(b.Reason))
	rt.Emit("supervisor_changed", map[string]any{"persona_version": version})
	return map[string]any{"changed": true, "version": version, "hash": embeddedHash}, nil
}

func syncPersona(ctx context.Context, rt *Runtime, text string, version int64) error {
	if err := applyPersona(ctx, rt, text); err != nil {
		return conflict("persona stored but projection sync is incomplete; retry the same text to repair", map[string]any{
			"reason": "persona_sync_incomplete", "stored": true, "version": version, "sync_error": lcDebug(err),
		})
	}
	return nil
}

func applyPersona(ctx context.Context, rt *Runtime, text string) error {
	sup, err := store.GetOrInit(ctx, rt.Store)
	if err != nil {
		return up(err)
	}
	if sup.BotID == nil {
		return nil
	}
	if err := rt.Setup.ProjectPersona(ctx, *sup.BotID, text); err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) {
			return lc
		}
		return up(err)
	}
	if err := rt.Setup.WriteFile(filepath.Join(rt.Setup.AgmDir(), "persona.md"), []byte(text)); err != nil {
		return up(err)
	}
	return nil
}

func lcDebug(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return fmt.Sprintf("%q", err.Error())
	}
	switch lc.Kind {
	case ports.LcUpstream:
		return fmt.Sprintf("Upstream(%q)", lc.Error())
	case ports.LcBad:
		return fmt.Sprintf("Bad(%q)", lc.Message)
	case ports.LcNotFound:
		return fmt.Sprintf("NotFound(%q)", lc.Message)
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
	}
	return fmt.Sprintf("%s(%s)", lcKindName(lc.Kind), lc.Error())
}

func lcKindName(k ports.LcErrorKind) string {
	switch k {
	case ports.LcConflict:
		return "Conflict"
	case ports.LcForbidden:
		return "Forbidden"
	case ports.LcUnavailable:
		return "Unavailable"
	case ports.LcUnprocessable:
		return "Unprocessable"
	case ports.LcUncommitted:
		return "Uncommitted"
	case ports.LcNotFound, ports.LcNotFoundValue, ports.LcBad, ports.LcBadValue, ports.LcUpstream:
	}
	return string(k)
}
