package cclass

import (
	"context"
	"fmt"
	"net/http"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PromoteRequest struct {
	_      struct{} `serde:"PromoteReq"`
	Name   *string  `json:"name" serde:"default"`
	Model  *string  `json:"model" serde:"default"`
	Effort *string  `json:"effort" serde:"default"`
}

type Promoter interface {
	Promote(ctx context.Context, botID string, req PromoteRequest) (map[string]any, error)
}

func init() {
	routeWrite(http.MethodPost, "/api/bots/{id}/promote", deps.UserAndBot, promoteBot)
	deps.RouteGroup("/api/bots/{id}/promote", group, deps.UserAndBot, http.HandlerFunc(promotePostOnly))
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		deps.RouteWrite(method, "/api/bots/{id}/promote", group, deps.UserAndBot, http.HandlerFunc(promotePostOnly))
	}
}

func promotePostOnly(w http.ResponseWriter, r *http.Request) {
	if current.Load() == nil {
		deps.Proxy(w, r)
		return
	}
	w.Header().Set("Allow", http.MethodPost)
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func refuseHandedOff(ctx context.Context, s *db.CoreStore, botID string) error {
	var to *string
	err := s.Read(func(c db.CoreConn) error {
		var err error
		to, err = db.BotHandedOffTo(ctx, c, botID)
		return err
	})
	switch {
	case err != nil:
		return up(fmt.Errorf("cannot tell whether bot `%s` was handed off: %w", botID, err))
	case to != nil:
		return ports.NewLcConflict("handed_off", map[string]any{
			"bot_id": botID, "handed_off_to": *to,
			"message": fmt.Sprintf("這個專案已移交給 %s 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。", *to),
		})
	}
	return nil
}

func promoteBot(ctx context.Context, q request) (any, error) {
	var req PromoteRequest
	if err := axumjson.OptionalBody(q.Request, &req); err != nil {
		return nil, err
	}
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		return nil, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{
			"error": "unsupported_on_windows", "reason": "unsupported_on_windows", "feature": "trusted transcript promotion",
		}}
	}
	rt := q.rt
	if rt.Store == nil {
		return nil, notWired("db")
	}
	if rt.Promoter == nil {
		return nil, notWired("promote")
	}
	id := q.PathValue("id")
	if err := refuseHandedOff(ctx, rt.Store, id); err != nil {
		return nil, err
	}
	return detach(ctx, rt, func(work context.Context) (map[string]any, error) {
		return rt.Promoter.Promote(work, id, req)
	})
}

type detached struct {
	out map[string]any
	err error
}

func detach(ctx context.Context, rt *Runtime, work func(context.Context) (map[string]any, error)) (map[string]any, error) {
	done := make(chan detached, 1)
	bg := context.WithoutCancel(ctx)
	if rt.Background != nil {
		bg = rt.Background
	}
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- detached{err: up(fmt.Errorf("detached work panicked: %v", p))}
			}
		}()
		out, err := work(bg)
		done <- detached{out: out, err: err}
	}()
	select {
	case r := <-done:
		return r.out, r.err
	case <-ctx.Done():
		return nil, up(ctx.Err())
	}
}
