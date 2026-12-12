package buildslots

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildlease"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
	"modernc.org/sqlite"
)

const (
	formContentType = "application/x-www-form-urlencoded"
	maxFormBody     = 2 << 20
	defaultHost     = "local"
)

func init() {
	deps.RouteWrite(http.MethodPost, "/build-slots/acquire", group, deps.SelfAuthenticated, http.HandlerFunc(postAcquire))
	deps.RouteWrite(http.MethodPost, "/build-slots/renew", group, deps.SelfAuthenticated, http.HandlerFunc(postRenew))
	deps.RouteWrite(http.MethodPost, "/build-slots/release", group, deps.SelfAuthenticated, http.HandlerFunc(postRelease))
}

var isCaged = db.IsCaged

type form map[string]string

func (f form) opt(k string) *string {
	if v, ok := f[k]; ok {
		return &v
	}
	return nil
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c != '\t' && (c < 0x20 || c >= 0x7f) {
			return false
		}
	}
	return true
}

func header(h http.Header, name string) (value string, present, readable bool) {
	vals := h.Values(name)
	if len(vals) == 0 {
		return "", false, false
	}
	if !visibleASCII(vals[0]) {
		return "", true, false
	}
	return vals[0], true, true
}

func readForm(r *http.Request, required []string, optional ...string) (form, bool) {
	ct, _, ok := header(r.Header, "Content-Type")
	if !ok || !strings.HasPrefix(ct, formContentType) {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxFormBody+1))
	rest := r.Body
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	if err != nil || len(raw) > maxFormBody {
		return nil, false
	}
	vals, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, false
	}
	for k, vs := range vals {
		if !utf8.ValidString(k) {
			return nil, false
		}
		for _, v := range vs {
			if !utf8.ValidString(v) {
				return nil, false
			}
		}
	}
	out := form{}
	for i, k := range append(append([]string(nil), required...), optional...) {
		vs := vals[k]
		switch {
		case len(vs) > 1:
			return nil, false
		case len(vs) == 1:
			out[k] = vs[0]
		case i < len(required):
			return nil, false
		}
	}
	return out, true
}

func leaseFor(w http.ResponseWriter, r *http.Request) (buildlease.Lease, *deps.Deps, bool) {
	d := deps.Current()
	if d == nil || d.DB == nil {
		deps.Proxy(w, r)
		return buildlease.Lease{}, nil, false
	}
	var store *db.CoreStore
	if d.Live && !db.IsShadow(d.DB) {
		store = d.LiveStore
	} else {
		store, _ = db.NewCoreStore(d.DB)
	}
	if store == nil {
		deps.Proxy(w, r)
		return buildlease.Lease{}, nil, false
	}
	return buildlease.Lease{Store: store, Lock: &buildcounts.SlotLock, Config: buildcounts.ConfigAt(config.PathIn(d.DataDir)).Fresh}, d, true
}

func writeJSON(w http.ResponseWriter, status int, v map[string]any) {
	raw, err := serdejson.MarshalSorted(v)
	if err != nil {
		raw = []byte(`{"error":"upstream","message":"encode"}`)
		status = http.StatusBadGateway
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, e *apierr.Error) {
	writeJSON(w, e.Status, e.Body)
}

func sqlxMessage(err error) string {
	var serr *sqlite.Error
	if !errors.As(err, &serr) {
		return err.Error()
	}
	msg := strings.TrimSuffix(serr.Error(), " (SQLITE_BUSY)")
	msg = strings.TrimSuffix(msg, fmt.Sprintf(" (%d)", serr.Code()))
	if _, detail, ok := strings.Cut(msg, ": "); ok {
		msg = detail
	}
	return fmt.Sprintf("error returned from database: (code: %d) %s", serr.Code(), msg)
}

func upstream(err error) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadGateway, Body: map[string]any{"error": "upstream", "message": sqlxMessage(err)}}
}

func badRequest(msg string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": msg}}
}

func fieldLimitMessage() string {
	return fmt.Sprintf("build-slot 欄位最多 %d 個字元", buildlease.MaxFieldChars)
}

func oversized(fields ...string) bool {
	for _, f := range fields {
		if utf8.RuneCountInString(f) > buildlease.MaxFieldChars {
			return true
		}
	}
	return false
}

func forbidden(body map[string]any) *apierr.Error {
	return &apierr.Error{Status: http.StatusForbidden, Body: body}
}

func unauthorized(msg string) *apierr.Error {
	return forbidden(map[string]any{"error": "unauthorized", "message": msg})
}

func ctEq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func authenticate(ctx context.Context, store *db.CoreStore, ui auth.Token, h http.Header, bodyBotID *string) (*string, *apierr.Error) {
	_, idPresent, _ := header(h, "X-AM-Bot-Id")
	_, tokenPresent, _ := header(h, "X-AM-Bot-Token")
	_, uiPresent, _ := header(h, "X-AM-Token")
	headerID := ""
	if v, _, ok := header(h, "X-AM-Bot-Id"); ok {
		headerID = strings.TrimSpace(v)
	}
	bodyID := ""
	if bodyBotID != nil {
		bodyID = strings.TrimSpace(*bodyBotID)
	}
	botToken := ""
	if v, _, ok := header(h, "X-AM-Bot-Token"); ok {
		botToken = strings.TrimSpace(v)
	}
	if idPresent || tokenPresent || bodyID != "" {
		if uiPresent {
			return nil, unauthorized("Bot identity cannot fall back to or mix with X-AM-Token")
		}
		if bodyID == "" || botToken == "" {
			return nil, unauthorized("need a matching X-AM-Bot-Id, bot_id, and X-AM-Bot-Token")
		}
		if idPresent && headerID != bodyID {
			return nil, unauthorized("X-AM-Bot-Id must match body bot_id")
		}
		var bot *db.Bot
		err := store.Read(func(q db.CoreConn) error {
			var err error
			bot, err = db.Fetch[db.Bot](ctx, q, bodyID)
			return err
		})
		if err != nil {
			return nil, upstream(err)
		}
		if bot != nil && bot.DeletedAt == nil && ctEq(botToken, bot.HookToken) {
			caged := true
			_ = store.Read(func(q db.CoreConn) error {
				c, err := isCaged(ctx, q, bodyID)
				caged = err != nil || c
				return nil
			})
			if caged {
				return nil, forbidden(map[string]any{"error": "forbidden", "reason": "restricted_bot"})
			}
			return &bodyID, nil
		}
	}
	presented := ""
	if v, _, ok := header(h, "X-AM-Token"); ok {
		presented = v
	}
	if presented != "" && ui != nil {
		if want, err := ui.Current(); err == nil && ctEq(presented, want) {
			return nil, nil
		}
	}
	return nil, unauthorized("need a matching X-AM-Bot-Token+bot_id, or X-AM-Token")
}

func postAcquire(w http.ResponseWriter, r *http.Request) {
	f, ok := readForm(r, []string{"holder"}, "bot_id", "purpose", "host")
	if !ok {
		deps.Proxy(w, r)
		return
	}
	l, d, ok := leaseFor(w, r)
	if !ok {
		return
	}
	host, ok := f["host"]
	if !ok {
		host = defaultHost
	}
	holder := strings.TrimSpace(f["holder"])
	if holder == "" {
		writeErr(w, badRequest("holder 不能是空的"))
		return
	}
	if oversized(f["holder"], f["purpose"], host) {
		writeErr(w, badRequest(fieldLimitMessage()))
		return
	}
	botID, aerr := authenticate(r.Context(), l.Store, d.UIToken, r.Header, f.opt("bot_id"))
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	got, err := l.Acquire(r.Context(), holder, botID, strings.TrimSpace(f["purpose"]), strings.TrimSpace(host))
	if err != nil {
		writeErr(w, upstream(err))
		return
	}
	switch got.Kind {
	case buildlease.Granted:
		cfg := l.Config()
		out := map[string]any{
			"granted":        true,
			"token":          got.Token,
			"expires_at":     got.ExpiresAt,
			"cargo_jobs":     cfg.CargoJobs,
			"test_threads":   cfg.EffectiveTestThreads(),
			"lease_ttl_secs": cfg.LeaseTTLSecs,
		}
		if home, ok := os.LookupEnv("HOME"); ok {
			if dir, max, ok := cfg.SameMachineSlotPool(home); ok {
				out["local_slot_dir"] = utf8lossy.String([]byte(dir))
				out["local_slot_max"] = max
			}
		}
		writeJSON(w, http.StatusOK, out)
	case buildlease.Waiting:
		writeJSON(w, http.StatusOK, map[string]any{
			"granted":          false,
			"active":           got.Active,
			"max_concurrent":   l.Config().EffectiveMaxConcurrent(),
			"since":            got.Since,
			"retry_after_secs": buildlease.RetryAfterSecs,
		})
	case buildlease.TooManyForBot:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":       "conflict",
			"reason":      "too_many_build_slots",
			"max_per_bot": buildlease.MaxRowsPerBot,
			"message":     "這顆 bot 同時佔著或排著的名額太多了；等手上的 cargo 跑完（或放掉）再要",
		})
	case buildlease.HolderOwnedByAnotherBot:
		writeErr(w, forbidden(map[string]any{
			"error":   "forbidden",
			"reason":  "holder_bot_mismatch",
			"message": "a bot may only reuse its own build slot holder",
		}))
	}
}

func postRenew(w http.ResponseWriter, r *http.Request) {
	f, ok := readForm(r, []string{"holder", "token"})
	if !ok {
		deps.Proxy(w, r)
		return
	}
	l, _, ok := leaseFor(w, r)
	if !ok {
		return
	}
	if oversized(f["holder"], f["token"]) {
		writeErr(w, badRequest(fieldLimitMessage()))
		return
	}
	expiresAt, result, err := l.Renew(r.Context(), strings.TrimSpace(f["holder"]), f["token"])
	switch {
	case err != nil:
		writeErr(w, upstream(err))
	case result == buildlease.Renewed:
		writeJSON(w, http.StatusOK, map[string]any{"renewed": true, "expires_at": expiresAt})
	case result == buildlease.TokenMismatch:
		writeErr(w, forbidden(map[string]any{"error": "token_mismatch"}))
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "build_slot"})
	}
}

func postRelease(w http.ResponseWriter, r *http.Request) {
	f, ok := readForm(r, []string{"holder", "token"}, "bot_id")
	if !ok {
		deps.Proxy(w, r)
		return
	}
	l, d, ok := leaseFor(w, r)
	if !ok {
		return
	}
	if oversized(f["holder"], f["token"]) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"released": false, "error": "bad_request", "message": fieldLimitMessage()})
		return
	}
	var botID *string
	if f["token"] == "" {
		id, aerr := authenticate(r.Context(), l.Store, d.UIToken, r.Header, f.opt("bot_id"))
		if aerr != nil {
			writeJSON(w, http.StatusForbidden, map[string]any{"released": false, "error": "unauthorized", "message": "取消等待要帶 bot 身份或 UI token"})
			return
		}
		botID = id
	}
	if err := l.ReleaseAs(r.Context(), strings.TrimSpace(f["holder"]), f["token"], botID); err != nil {
		slog.Error("build scheduler: could not release a slot; it stays held until its lease expires", "holder", f["holder"], "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"released": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": true})
}
