package releasetriage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const Group = "release-triage"

const maxBody = 2 << 20

var current atomic.Pointer[releasetriage.Service]

func Configure(s *releasetriage.Service) {
	if !s.Ready() {
		s = nil
	}
	current.Store(s)
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/release-triage/verdicts", Group, deps.UserAndBot, http.HandlerFunc(postVerdicts))
	deps.RouteWrite(http.MethodPost, "/api/release-triage/dispatched", Group, deps.UserAndBot, http.HandlerFunc(postDispatched))
	deps.RouteWrite(http.MethodPost, "/api/release-triage/auto", Group, deps.UserAndBot, http.HandlerFunc(postAuto))
	deps.RouteWrite(http.MethodPost, "/api/release-triage/publish", Group, deps.UserAndBot, http.HandlerFunc(postPublish))
}

func service(w http.ResponseWriter, r *http.Request) (*releasetriage.Service, bool) {
	s := current.Load()
	if deps.Current() == nil || s == nil {
		deps.Proxy(w, r)
		return nil, false
	}
	return s, true
}

func jsonContentType(h http.Header) bool {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && (mt == "application/json" || strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if jsonContentType(r.Header) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		rest := r.Body
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), rest), rest}
		if err == nil && len(raw) <= maxBody && serdejson.Unmarshal(raw, v) == nil {
			return true
		}
	}
	deps.Proxy(w, r)
	return false
}

func respond(w http.ResponseWriter, body map[string]any, err error) {
	status := http.StatusOK
	if err != nil {
		status, body = problem(w, err)
	}
	raw, err := serdejson.MarshalSorted(body)
	if err != nil {
		slog.Warn("release-triage 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func problem(w http.ResponseWriter, err error) (int, map[string]any) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return http.StatusBadGateway, map[string]any{"error": "upstream", "message": err.Error()}
	}
	switch lc.Kind {
	case ports.LcNotFound:
		return lc.HTTPStatus(), map[string]any{"error": "not_found", "what": lc.Message}
	case ports.LcBad:
		return lc.HTTPStatus(), map[string]any{"error": "bad_request", "message": lc.Message}
	case ports.LcUpstream:
		return lc.HTTPStatus(), map[string]any{"error": "upstream", "message": lc.Message}
	case ports.LcUnavailable:
		w.Header().Set("Retry-After", strconv.Itoa(10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	return lc.HTTPStatus(), lc.Body
}

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func badRequest(message string) error {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func forbidden(reason, message string) error {
	body := map[string]any{"error": "forbidden", "reason": reason}
	if message != "" {
		body["message"] = message
	}
	return &ports.LcError{Kind: ports.LcForbidden, Body: body}
}

func ordinaryBot(ctx context.Context, s *db.CoreStore) (string, error) {
	p, ok := auth.FromContext(ctx)
	if !ok {
		return "", forbidden("principal_unknown", "")
	}
	if p.Kind != auth.Bot {
		return "", nil
	}
	role, err := store.RoleOfBot(ctx, s, p.BotID)
	if err != nil {
		return "", up(err)
	}
	if role != nil {
		return "", nil
	}
	return p.BotID, nil
}

func botVerdictBinding(ctx context.Context, s *db.CoreStore, caller string, row triageledger.Row, gen *int64) (*triageledger.Binding, error) {
	ours := false
	if row.AssignedBotID != nil {
		if err := s.Read(func(q db.CoreConn) error {
			var err error
			ours, err = triageledger.BotWithin(ctx, q, caller, *row.AssignedBotID)
			return err
		}); err != nil {
			return nil, up(err)
		}
	}
	switch {
	case !ours:
		return nil, forbidden("not_assigned", "")
	case gen == nil:
		return nil, forbidden("dispatch_gen_required", "交回時要帶 `dispatch_gen`（`agm release-triage show` 那一列的值）")
	case row.Status != triageledger.StatusDispatched:
		return nil, ports.NewLcConflict("not_awaiting_verdict", map[string]any{"status": row.Status})
	case *gen != row.DispatchGen:
		return nil, ports.NewLcConflict("stale_assignment", map[string]any{"message": "這份交辦已被換掉（代數不符），請用最新的 show 再交"})
	}
	return &triageledger.Binding{BotID: *row.AssignedBotID, Gen: row.DispatchGen}, nil
}

func postVerdicts(w http.ResponseWriter, r *http.Request) {
	s, ok := service(w, r)
	if !ok {
		return
	}
	if s.AnalysisGap() != "" {
		deps.Proxy(w, r)
		return
	}
	var sub triageledger.Submission
	if !decode(w, r, &sub) {
		return
	}
	out, err := submitVerdicts(r.Context(), s, sub)
	respond(w, out, err)
}

func versionOf(raw string) (string, error) {
	v, ok := triageledger.VersionString(raw)
	if !ok {
		return "", badRequest(fmt.Sprintf("version `%s` 看不出版本", raw))
	}
	return v, nil
}

func submitVerdicts(ctx context.Context, s *releasetriage.Service, sub triageledger.Submission) (map[string]any, error) {
	if !triageledger.Supported(sub.Kind) {
		return nil, releasetriage.UnsupportedKind(sub.Kind)
	}
	version, err := versionOf(sub.Version)
	if err != nil {
		return nil, err
	}
	row, err := triageledger.Get(ctx, s.Store, sub.Kind, version)
	if err != nil {
		return nil, up(err)
	}
	if row == nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: fmt.Sprintf("帳本沒有 %s %s", sub.Kind, version)}
	}
	caller, err := ordinaryBot(ctx, s.Store)
	if err != nil {
		return nil, err
	}
	var cas *triageledger.Binding
	if caller != "" {
		if cas, err = botVerdictBinding(ctx, s.Store, caller, *row, sub.DispatchGen); err != nil {
			return nil, err
		}
	} else if !slices.Contains([]string{triageledger.StatusPending, triageledger.StatusDispatched, triageledger.StatusFailed}, row.Status) {
		return nil, ports.NewLcConflict("not_awaiting_verdict", map[string]any{"status": row.Status})
	}
	return s.AcceptSubmission(ctx, sub, version, *row, cas)
}

type dispatchedIn struct {
	Kind     string   `json:"kind"`
	Versions []string `json:"versions"`
	BotID    string   `json:"bot_id"`
}

func postDispatched(w http.ResponseWriter, r *http.Request) {
	s, ok := service(w, r)
	if !ok {
		return
	}
	var in dispatchedIn
	if !decode(w, r, &in) {
		return
	}
	out, err := markDispatched(r.Context(), s.Store, in)
	respond(w, out, err)
}

func markDispatched(ctx context.Context, s *db.CoreStore, in dispatchedIn) (map[string]any, error) {
	if !triageledger.Supported(in.Kind) {
		return nil, badRequest(fmt.Sprintf("kind `%s` 沒有分診規則", in.Kind))
	}
	var bot *db.Bot
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, in.BotID)
		return err
	}); err != nil {
		return nil, up(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return nil, badRequest(fmt.Sprintf("bot_id `%s` 不是現存的 bot", in.BotID))
	}
	var versions []string
	for _, v := range in.Versions {
		if n, ok := triageledger.VersionString(v); ok && !slices.Contains(versions, n) {
			versions = append(versions, n)
		}
	}
	n, err := triageledger.MarkDispatched(ctx, s, in.Kind, versions, in.BotID)
	var not *triageledger.NotPending
	if errors.As(err, &not) {
		return nil, ports.NewLcConflict("not_pending", map[string]any{
			"version": not.Version, "message": "這一版不是 pending（已派出、已判完或帳本沒有），整批沒有標記",
		})
	}
	if err != nil {
		return nil, up(err)
	}
	return map[string]any{"kind": in.Kind, "dispatched": n, "bot_id": in.BotID}, nil
}

type autoIn struct {
	Kind       string   `json:"kind"`
	Versions   []string `json:"versions"`
	BinaryDiff *string  `json:"binary_diff"`
	CheckOnly  bool     `json:"check_only" serde:"default"`
}

func postAuto(w http.ResponseWriter, r *http.Request) {
	s, ok := service(w, r)
	if !ok {
		return
	}
	if s.AnalysisGap() != "" {
		deps.Proxy(w, r)
		return
	}
	var in autoIn
	if !decode(w, r, &in) {
		return
	}
	if in.CheckOnly {
		respond(w, map[string]any{"enabled": s.ModelEnabled(r.Context())}, nil)
		return
	}
	out, err := s.RunAuto(r.Context(), in.Kind, in.Versions, in.BinaryDiff)
	respond(w, out, err)
}

type publishIn struct {
	Kind    *string `json:"kind"`
	Version *string `json:"version"`
	DryRun  bool    `json:"dry_run" serde:"default"`
}

func postPublish(w http.ResponseWriter, r *http.Request) {
	s, ok := service(w, r)
	if !ok {
		return
	}
	if s.AnalysisGap() != "" {
		deps.Proxy(w, r)
		return
	}
	var in publishIn
	if len(r.Header.Values("Content-Type")) > 0 && !decode(w, r, &in) {
		return
	}
	out, err := publish(r.Context(), s, in)
	respond(w, out, err)
}

func publish(ctx context.Context, s *releasetriage.Service, in publishIn) (map[string]any, error) {
	if in.Kind != nil && !triageledger.Supported(*in.Kind) {
		return nil, releasetriage.UnsupportedKind(*in.Kind)
	}
	if in.Version != nil {
		v, err := versionOf(*in.Version)
		if err != nil {
			return nil, err
		}
		in.Version = &v
	}
	if in.DryRun {
		return s.DryRun(ctx, in.Kind, in.Version)
	}
	return s.PublishJudged(ctx, in.Kind, in.Version)
}
