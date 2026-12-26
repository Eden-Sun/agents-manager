package maint

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type Error struct {
	Kind   string
	Msg    string
	Detail map[string]any
}

func (e *Error) Error() string { return e.Msg }

func conflict(msg string, detail map[string]any) *Error {
	return &Error{Kind: "conflict", Msg: msg, Detail: detail}
}

type TypingView interface {
	Active(bot ports.BotID) (ports.TurnID, bool)
	WhileQuiet(exclude *ports.BotID, take func() error) (quiet bool, err error)
}

type Deps struct {
	Store       *db.CoreStore
	Probes      ports.HostProbes
	Account     ports.LocalAccountView
	Emit        Emit
	CodeCommits func(ctx context.Context) uint64
	ActiveCall  func() (string, bool)
	Typing      TypingView
	PhoneInUse  func() bool
}

type WindowPort struct {
	Store *db.CoreStore
}

func (WindowPort) PortMode() ports.Mode { return ports.ModeLive }

func (p WindowPort) WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	h, u := WindowHeldNow(ctx, p.Store)
	return h, u, nil
}

func WindowHeldNow(ctx context.Context, s *db.CoreStore) (*ports.WindowHeld, *ports.WindowUnreadable) {
	now := db.Now()
	for _, resource := range Exclusive {
		l, err := store.LeaseByResource(ctx, s, resource)
		if err != nil {
			return nil, unreadable(resource, err)
		}
		if l == nil {
			continue
		}
		if l.ReleasedAt == nil && (l.ExpiresAt == nil || !parses(*l.ExpiresAt)) {
			return nil, unreadable(resource, fmt.Sprintf("lease is not released but its expires_at is unreadable: %v", deref(l.ExpiresAt)))
		}
		if l.HeldAt(now) {
			return &ports.WindowHeld{Resource: resource, Owner: deref(l.Owner), Fence: l.Fence, ExpiresAt: deref(l.ExpiresAt)}, nil
		}
	}
	return nil, nil
}

func parses(t string) bool {
	_, ok := rstime.ParseRFC3339(t)
	return ok
}

func unreadable(resource string, err any) *ports.WindowUnreadable {
	msg := fmt.Sprint(err)
	if e, ok := err.(error); ok {
		msg = e.Error()
	}
	slog.Error("restart window state unreadable: failing closed (no new work goes in)", "resource", resource, "error", msg)
	return &ports.WindowUnreadable{Resource: resource, Error: msg}
}

func HeldDetail(h *ports.WindowHeld, now string) map[string]any {
	return map[string]any{
		"reason":           "maintenance_window",
		"resource":         h.Resource,
		"held_by":          h.Owner,
		"fence":            h.Fence,
		"expires_at":       h.ExpiresAt,
		"retry_after_secs": WaitedSecs(now, h.ExpiresAt),
		"retryable":        true,
		"sent":             false,
		"message": fmt.Sprintf("%s 正在進行維護（%s 窗口），到 %s 為止不送新的 prompt；窗口關閉或過期就自動恢復。",
			h.Owner, h.Resource, h.ExpiresAt),
	}
}

func UnreadableDetail(u *ports.WindowUnreadable) map[string]any {
	return map[string]any{
		"reason":           "maintenance_state_unavailable",
		"resource":         u.Resource,
		"retry_after_secs": ports.UnreadableRetrySecs,
		"retryable":        true,
		"sent":             false,
		"message":          fmt.Sprintf("讀不到 %s 維護窗口的狀態，所以不送新的 prompt（不確定有沒有窗口）；稍後原樣重送即可。", u.Resource),
	}
}

func DispatchPaused(ctx context.Context, s *db.CoreStore) (*string, *ports.WindowUnreadable) {
	h, u := WindowHeldNow(ctx, s)
	if u != nil {
		return nil, u
	}
	if h == nil {
		return nil, nil
	}
	exp := h.ExpiresAt
	return &exp, nil
}

func PauseNote(until string) string {
	return "restart window held until " + until
}

func WindowClosed(ctx context.Context, s *db.CoreStore, why string) int64 {
	n, err := store.ClearRestartHolds(ctx, s)
	if err != nil {
		slog.Warn("could not lift restart-window holds", "error", err, "why", why)
		return 0
	}
	if n > 0 {
		slog.Info("restart window closed; held assignments go out on the next pass", "released", n, "why", why)
	}
	return n
}

var RacePoint func(point, key string)

func raceHit(point, key string) {
	if RacePoint != nil {
		RacePoint(point, key)
	}
}

func Release(ctx context.Context, d Deps, resource, owner string, fence int64, proof store.LeaseProof) (bool, error) {
	held, err := store.LeaseByResource(ctx, d.Store, resource)
	if err != nil {
		return false, err
	}
	if held == nil {
		return false, nil
	}
	if !proof.Allows(held.LeaseToken) {
		return false, errors.New("lease_token_mismatch")
	}
	if held.LeaseToken == nil {
		slog.Warn("released a lease created before lease tokens existed; no proof was possible", "resource", resource, "owner", owner)
	}
	var released bool
	if proof.IsForced() {
		released, err = store.ForceReleaseLease(ctx, d.Store, resource, held.Fence)
	} else {
		released, err = store.ReleaseLease(ctx, d.Store, resource, owner, fence)
	}
	if err != nil {
		return false, err
	}
	if released {
		key := resource
		if held.LeaseToken != nil {
			key = *held.LeaseToken
		}
		raceHit("lease_release_after_mark", key)
	}
	if released && held.ApprovalID != nil {
		ap, err := store.ApprovalByID(ctx, d.Store, *held.ApprovalID)
		if err == nil && ap != nil && ap.Status == "approved" {
			why := ReleasedReason
			if proof.IsForced() {
				why = ForceReleasedReason
			}
			_, _ = store.DecideApprovalFrom(ctx, d.Store, ap.ID, "approved", "consumed", owner, &why, nil)
		}
	}
	if released && slices.Contains(Exclusive, resource) {
		if h, u := WindowHeldNow(ctx, d.Store); h == nil && u == nil {
			WindowClosed(ctx, d.Store, "lease released")
		}
	}
	return released, nil
}

func ReleaseRestartOnStartup(ctx context.Context, d Deps) {
	for _, resource := range Exclusive {
		l, err := store.LeaseByResource(ctx, d.Store, resource)
		if err != nil {
			slog.Warn("daemon started: could not read the restart lease", "resource", resource, "error", err)
			continue
		}
		if l == nil || l.ReleasedAt != nil {
			continue
		}
		owner := deref(l.Owner)
		escalated := detailEscalated(l.DetailJSON)
		released, err := Release(ctx, d, resource, owner, l.Fence, store.LeaseProof{Kind: store.LeaseProofForced})
		if err != nil {
			slog.Warn("daemon started: could not release the restart lease", "resource", resource, "error", err)
			continue
		}
		if !released {
			continue
		}
		slog.Info("daemon started: released the restart lease left from before the restart", "resource", resource, "owner", owner, "fence", l.Fence, "escalated", escalated)
		if escalated {
			slog.Warn("上一次換版是升級後（縮小封鎖面）才拿到窗口的，不是等到全靜止", "resource", resource, "owner", owner)
		}
		if d.Emit != nil {
			cur, _ := store.LeaseByResource(ctx, d.Store, resource)
			var payload any
			if cur != nil {
				payload = cur.ToJSON(db.Now())
			}
			d.Emit("supervisor_changed", map[string]any{"lease": payload})
		}
	}
	WindowClosed(ctx, d.Store, "daemon started")
}

func detailEscalated(raw string) bool {
	var m map[string]any
	if err := jsonUnmarshal(raw, &m); err != nil {
		return false
	}
	safety, _ := m["safety"].(map[string]any)
	v, _ := safety["escalated"].(bool)
	return v
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
