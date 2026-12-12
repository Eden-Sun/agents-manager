package rewind

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	rw "github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
	runner "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/rewind"
)

type Runtime struct {
	Ready   func() bool
	Store   *db.CoreStore
	Locks   ports.BotLock
	PaneFor func(ctx context.Context, run db.Run) (rw.Pane, error)
	Timing  rw.Timing
}

var runtime atomic.Pointer[Runtime]

func Configure(rt Runtime) {
	runtime.Store(&rt)
}

func Reset() { runtime.Store(nil) }

type rewindIn struct {
	MessageID      string  `json:"message_id"`
	ClearComposer  bool    `json:"clear_composer"`
	ExpectComposer *string `json:"expect_composer"`
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/rewind", "rewind", deps.UserAndProxiedBot, http.HandlerFunc(serve))
}

func serve(w http.ResponseWriter, r *http.Request) {
	rt := runtime.Load()
	if d := deps.Current(); d != nil && !d.Standalone && (rt == nil || !deps.CanEmit()) {
		deps.Proxy(w, r)
		return
	}
	if rt == nil || rt.Store == nil || rt.Locks == nil || rt.PaneFor == nil || rt.Ready == nil || !rt.Ready() || !deps.CanEmit() {
		apierr.JSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable", "reason": "not_wired", "what": "rewind"})
		return
	}
	var in rewindIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		(&apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": err.Error()}}).Write(w)
		return
	}
	var clear *string
	if in.ClearComposer {
		text := ""
		if in.ExpectComposer != nil {
			text = *in.ExpectComposer
		}
		clear = &text
	}
	res := runner.New(runner.Deps{
		Store:   rt.Store,
		Locks:   rt.Locks,
		PaneFor: rt.PaneFor,
		Emit: func(ctx context.Context, kind string, payload map[string]any) {
			deps.EmitAfterCommit(kind, payload)()
		},
		Timing: rt.Timing,
	})
	out, err := res.Rewind(r.Context(), r.PathValue("id"), in.MessageID, nil, clear)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) {
			(&apierr.Error{Status: lc.HTTPStatus(), Body: lc.Body}).Write(w)
			return
		}
		apierr.Upstream(err).Write(w)
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{
		"rewound":      true,
		"message_id":   out.MessageID,
		"text":         out.Text,
		"hidden":       out.Hidden,
		"pane_cleared": out.PaneCleared,
	})
}
