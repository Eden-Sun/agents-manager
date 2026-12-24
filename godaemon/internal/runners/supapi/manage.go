package supapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type fallbackIn struct {
	Model *string `json:"model"`
}

func postSetup(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Setup == nil || rt.Controller == nil || rt.Status == nil || rt.Respawn == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("setup")
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	_, botID, deployed, err := rt.Setup.EnsureEnv(ctx)
	if err != nil {
		return nil, err
	}
	sup, err := store.GetOrInit(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	if sup.Generation == 0 {
		rt.Respawn(ctx)
	}
	rt.Controller.Reconcile(ctx)
	rt.Emit("supervisor_changed", map[string]any{"bot_id": botID})
	out, err := rt.Status.StatusJSON(ctx)
	if err != nil {
		return nil, err
	}
	out["deployed"] = deployed
	return out, nil
}

func postStart(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Controller == nil || rt.Status == nil || rt.Lock == nil {
		return nil, notWired("start")
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rt.Controller.StartRequested(ctx); err != nil {
		return nil, err
	}
	return rt.Status.StatusJSON(ctx)
}

func postStop(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Controller == nil || rt.Status == nil || rt.Lock == nil {
		return nil, notWired("stop")
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rt.Controller.StopRequested(ctx); err != nil {
		return nil, err
	}
	return rt.Status.StatusJSON(ctx)
}

func postFallback(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Switcher == nil || rt.Status == nil || rt.Lock == nil {
		return nil, notWired("fallback")
	}
	var b fallbackIn
	if _, err := decodeOptional(r, &b); err != nil {
		return nil, err
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	sup, err := store.GetOrInit(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	var next string
	switch {
	case b.Model == nil:
		next = responder.OtherCandidate(sup.ActiveModel)
	case contains(responder.Candidates[:], *b.Model):
		next = responder.Candidate(*b.Model)
	default:
		return nil, bad(fmt.Sprintf("unknown supervisor model `%s` (one of %s)", *b.Model, rustStrList(responder.Candidates[:])))
	}
	switched, err := rt.Switcher.SwitchCandidate(ctx, next, "requested", nil)
	if err != nil {
		return nil, err
	}
	out, err := rt.Status.StatusJSON(ctx)
	if err != nil {
		return nil, err
	}
	out["switched"] = switched
	return out, nil
}

func rustStrList(v []string) string {
	s := "["
	for i, x := range v {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("%q", x)
	}
	return s + "]"
}

func unprocessable(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnprocessable, Body: body}
}

func asErr[T error](err error, target *T) bool {
	return errors.As(err, target)
}

func assignmentByID(ctx context.Context, s *db.CoreStore, id string) (*supervisorinbox.Assignment, error) {
	var a *supervisorinbox.Assignment
	err := s.Read(func(q db.CoreConn) error {
		var err error
		a, err = supervisorinbox.AssignmentByID(ctx, q, id)
		return err
	})
	return a, err
}
