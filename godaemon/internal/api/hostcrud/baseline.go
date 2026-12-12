package hostcrud

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostbaseline"
)

func (e Env) WithBaseline(s *hostbaseline.Service) Env {
	e.RefreshTools = func(ctx context.Context, host string) (map[string]any, error) {
		out, err := s.RefreshTools(ctx, host)
		return out, baselineErr(err)
	}
	e.BackupList = BackupListVia(func(ctx context.Context, host, script string) (string, error) {
		out, err := s.ListBackups(ctx, host, script)
		return out, baselineErr(err)
	})
	e.BaselinePlan = func(ctx context.Context, host string) (map[string]any, error) {
		out, err := s.Plan(ctx, host)
		return out, baselineErr(err)
	}
	e.BaselineApply = func(ctx context.Context, host, planRev string, ids *[]string) (map[string]any, error) {
		out, err := s.Apply(ctx, host, planRev, ids)
		return out, baselineErr(err)
	}
	e.BaselineRestore = func(ctx context.Context, host, backupID string) (map[string]any, error) {
		out, err := s.Restore(ctx, host, backupID)
		return out, baselineErr(err)
	}
	return e
}

func baselineErr(err error) error {
	switch {
	case errors.Is(err, hostbaseline.ErrHostNotFound):
		return ErrHostNotFound
	case errors.Is(err, hostbaseline.ErrSuperseded):
		return ErrHostSuperseded
	}
	return err
}

func (h *Handlers) answer(w http.ResponseWriter, out map[string]any, err error) {
	if err != nil {
		h.hostErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func notWired(w http.ResponseWriter, what string) {
	writeErr(w, http.StatusServiceUnavailable, "", map[string]any{"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false})
}

func (h *Handlers) baselinePlan(w http.ResponseWriter, r *http.Request) {
	if h.env.BaselinePlan == nil {
		notWired(w, "baseline_plan")
		return
	}
	out, err := h.env.BaselinePlan(r.Context(), r.PathValue("name"))
	h.answer(w, out, err)
}

type baselineApply struct {
	PlanRev string    `json:"plan_rev"`
	IDs     *[]string `json:"ids"`
}

func (h *Handlers) baselineApply(w http.ResponseWriter, r *http.Request) {
	var b baselineApply
	if rej := decodeBody(r, &b); rej != nil {
		writeJSON(w, rej.status, map[string]any{"error": "bad_request", "message": rej.message})
		return
	}
	if h.env.BaselineApply == nil {
		notWired(w, "baseline_apply")
		return
	}
	out, err := h.env.BaselineApply(r.Context(), r.PathValue("name"), b.PlanRev, b.IDs)
	h.answer(w, out, err)
}

type baselineRestore struct {
	BackupID string `json:"backup_id"`
}

func (h *Handlers) baselineRestore(w http.ResponseWriter, r *http.Request) {
	var b baselineRestore
	if rej := decodeBody(r, &b); rej != nil {
		writeJSON(w, rej.status, map[string]any{"error": "bad_request", "message": rej.message})
		return
	}
	if h.env.BaselineRestore == nil {
		notWired(w, "baseline_restore")
		return
	}
	out, err := h.env.BaselineRestore(r.Context(), r.PathValue("name"), b.BackupID)
	h.answer(w, out, err)
}
