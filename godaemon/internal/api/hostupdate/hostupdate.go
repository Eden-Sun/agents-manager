package hostupdate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const Group = "hostupdate"

const maxBody = 2 << 20

type Updater interface {
	Start(ctx context.Context, h http.Header, host string, kind, target *string, runner cliupdate.Runner) (map[string]any, error)
}

type Runtime struct {
	Updates      Updater
	Runner       cliupdate.Runner
	ClearAttempt func(ctx context.Context, host, kind string)
	Gaps         func() []string
}

func (rt *Runtime) ready() bool { return rt != nil && (rt.Gaps == nil || len(rt.Gaps()) == 0) }

var current atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("hostupdate: every dependency is required")

func Configure(rt Runtime) error {
	if rt.Updates == nil || rt.Runner == nil || rt.ClearAttempt == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/cli-update", Group, deps.UserOnly, http.HandlerFunc(postCLIUpdate))
}

type updateBody struct {
	Kind          *string `json:"kind"`
	TargetVersion *string `json:"target_version"`
}

func postCLIUpdate(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if !rt.ready() {
		deps.Proxy(w, r)
		return
	}
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeLc(w, forbidden("principal_unknown"))
		return
	}
	if p.Kind != auth.User {
		writeLc(w, forbidden("user_only"))
		return
	}
	var body updateBody
	if rej := decodeOptional(r, &body); rej != nil {
		writeJSON(w, rej.status, map[string]any{"error": "bad_request", "message": rej.message})
		return
	}
	host := r.PathValue("name")
	if body.Kind != nil {
		rt.ClearAttempt(r.Context(), host, *body.Kind)
	}
	out, err := rt.Updates.Start(r.Context(), r.Header, host, body.Kind, body.TargetVersion, rt.Runner)
	if err != nil {
		var lc *ports.LcError
		if !errors.As(err, &lc) {
			lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
		}
		writeLc(w, lc)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostupdate 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeLc(w http.ResponseWriter, e *ports.LcError) {
	switch e.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Message})
	case ports.LcUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Error()})
	case ports.LcUnavailable:
		retry := int64(10)
		if n, ok := e.Body["retry_after_secs"].(int64); ok {
			retry = max(n, 1)
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeJSON(w, http.StatusServiceUnavailable, e.Body)
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		writeJSON(w, e.HTTPStatus(), e.Body)
	default:
		writeJSON(w, e.HTTPStatus(), e.Body)
	}
}

type bodyRejection struct {
	status  int
	message string
}

func decodeOptional(r *http.Request, v any) *bodyRejection {
	if len(r.Header.Values("Content-Type")) == 0 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return &bodyRejection{http.StatusRequestEntityTooLarge, "Failed to buffer the request body: length limit exceeded"}
	}
	mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if perr != nil || (mt != "application/json" && (!strings.HasPrefix(mt, "application/") || !strings.HasSuffix(mt, "+json"))) {
		return &bodyRejection{http.StatusUnsupportedMediaType, "Expected request with `Content-Type: application/json`"}
	}
	if !json.Valid(raw) {
		return &bodyRejection{http.StatusBadRequest, "Failed to parse the request body as JSON"}
	}
	if err := serdejson.UnmarshalWithOptions(raw, v, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
		return &bodyRejection{http.StatusUnprocessableEntity,
			"Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}
