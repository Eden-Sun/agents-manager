package maint

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func jsonUnmarshal(raw string, v any) error {
	return serdejson.UnmarshalString(raw, v)
}

type Escalation struct {
	ApprovalID  string
	WaitedSecs  int64
	Escalated   bool
	PhoneBlocks bool
}

func (d Deps) EscalationFor(ctx context.Context, approvalID *string) (*Escalation, error) {
	now := db.Now()
	var found *store.Approval
	if approvalID != nil {
		a, err := store.ApprovalByID(ctx, d.Store, *approvalID)
		if err != nil {
			return nil, err
		}
		if a != nil && a.Status == "approved" && slices.Contains(Resources, a.Purpose) {
			exp, ok := a.EffectiveExpiry()
			if !(ok && cmpTS(exp, now) <= 0) {
				found = a
			}
		}
	} else {
		a, err := store.OldestLiveWindowApproval(ctx, d.Store, now)
		if err != nil {
			return nil, err
		}
		found = a
	}
	if found == nil {
		return nil, nil
	}
	esc := d.escalationWithoutProbe(found, now)
	if esc != nil && !esc.Escalated {
		esc.Escalated = BehindEscalates(d.codeCommits(ctx))
	}
	return esc, nil
}

func (d Deps) escalationWithoutProbe(found *store.Approval, now string) *Escalation {
	since, ok := found.WaitingSince()
	if !ok {
		return nil
	}
	waited := WaitedSecs(since, now)
	byUser := d.Account != nil && d.Account.DeployUserEscalated(found.ID)
	auto := d.PhoneInUse != nil && found.DecidedBy != nil && *found.DecidedBy == DaemonSwapActor
	escalated := byUser || auto || waited >= EscalateAfterSecs()
	return &Escalation{ApprovalID: found.ID, WaitedSecs: waited, Escalated: escalated, PhoneBlocks: auto && !byUser && d.PhoneInUse()}
}

type behindProbe struct {
	done chan struct{}
	n    uint64
}

var behind struct {
	pending *behindProbe
	mu      sync.Mutex
	at      time.Time
	n       uint64
	set     bool
}

func (d Deps) codeCommits(ctx context.Context) uint64 {
	if d.CodeCommits != nil {
		return d.CodeCommits(ctx)
	}
	if d.Probes == nil {
		return 0
	}
	behind.mu.Lock()
	if behind.set && time.Since(behind.at) < time.Minute {
		n := behind.n
		behind.mu.Unlock()
		return n
	}
	if pending := behind.pending; pending != nil {
		behind.mu.Unlock()
		select {
		case <-ctx.Done():
			return 0
		case <-pending.done:
			return pending.n
		}
	}
	pending := &behindProbe{done: make(chan struct{})}
	behind.pending = pending
	behind.mu.Unlock()

	info, err := d.Probes.DeployBehind(ctx)
	behind.mu.Lock()
	if err == nil {
		pending.n = uint64(max(info.CodeCommits, 0))
		behind.at, behind.n, behind.set = time.Now(), pending.n, true
	}
	behind.pending = nil
	close(pending.done)
	behind.mu.Unlock()
	return pending.n
}

func activeRun(ctx context.Context, s *db.CoreStore, botID string) (*db.Run, error) {
	var out *db.Run
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return out, err
}

func inFlightTurn(ctx context.Context, s *db.CoreStore, runID string) (*db.Turn, error) {
	var out *db.Turn
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.InFlightTurn(ctx, q, runID)
		return err
	})
	return out, err
}

func (d Deps) HeldLeases(ctx context.Context, owner *string) ([]map[string]any, error) {
	now := db.Now()
	out := []map[string]any{}
	for _, resource := range Resources {
		l, err := store.LeaseByResource(ctx, d.Store, resource)
		if err != nil {
			return nil, err
		}
		if l == nil || !l.HeldAt(now) {
			continue
		}
		own := owner != nil && l.Owner != nil && *l.Owner == *owner
		out = append(out, map[string]any{"resource": resource, "owner": l.Owner, "own": own, "fence": l.Fence, "expires_at": l.ExpiresAt})
	}
	return out, nil
}

func optional(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func (d Deps) Safety(ctx context.Context, exclude []string, approvalID *string, owner *string) (map[string]any, error) {
	bots, err := store.LiveBots(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	sup, err := store.GetOrInit(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	working := []map[string]any{}
	blocked := []map[string]any{}
	inFlight := []map[string]any{}
	delivering := []map[string]any{}
	calls := []map[string]any{}
	unreadableList := []map[string]any{}
	typing := false
	botNames := make(map[string]string, len(bots))
	for _, b := range bots {
		botNames[b.ID] = b.Name
		if slices.Contains(exclude, b.ID) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		turn, err := store.DeliveryCriticalForBot(ctx, d.Store, b.ID)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		typed, isTyping := "", false
		if d.Typing != nil {
			typed, isTyping = d.Typing.Active(b.ID)
		}
		switch {
		case err != nil:
			slog.Warn("safety probe could not read this bot's delivery state", "bot", b.ID, "error", err)
			unreadableList = append(unreadableList, map[string]any{"bot_id": b.ID, "name": b.Name})
		case turn != nil:
			delivering = append(delivering, map[string]any{"bot_id": b.ID, "name": b.Name, "turn_id": *turn})
		case isTyping:
			delivering = append(delivering, map[string]any{"bot_id": b.ID, "name": b.Name, "turn_id": optional(typed)})
		}
		typing = typing || isTyping
		run, err := activeRun(ctx, d.Store, b.ID)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			slog.Warn("safety probe could not read this bot's run", "bot", b.ID, "error", err)
			unreadableList = append(unreadableList, map[string]any{"bot_id": b.ID, "name": b.Name})
			continue
		}
		if run == nil {
			continue
		}
		switch run.AgentStatus {
		case "working":
			working = append(working, map[string]any{"bot_id": b.ID, "name": b.Name, "is_supervisor": sup.BotID != nil && *sup.BotID == b.ID})
		case "blocked":
			blocked = append(blocked, map[string]any{"bot_id": b.ID, "name": b.Name})
		}
		ft, err := inFlightTurn(ctx, d.Store, run.ID)
		switch {
		case err != nil && ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			slog.Warn("safety probe could not read this bot's in-flight turn", "bot", b.ID, "error", err)
			unreadableList = append(unreadableList, map[string]any{"bot_id": b.ID, "name": b.Name})
		case ft != nil:
			inFlight = append(inFlight, map[string]any{"bot_id": b.ID, "turn_id": ft.ID})
		}
	}
	open, err := store.OpenAssignments(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	held, err := d.HeldLeases(ctx, owner)
	if err != nil {
		return nil, err
	}
	heldByOthers := 0
	for _, l := range held {
		if own, _ := l["own"].(bool); !own {
			heldByOthers++
		}
	}
	if d.ActiveCalls != nil {
		for _, callBotID := range d.ActiveCalls() {
			if callBotID == "" {
				continue
			}
			name, known := botNames[callBotID]
			if !known {
				name = callBotID
			}
			calls = append(calls, map[string]any{"bot_id": callBotID, "name": name})
		}
	}
	esc, err := d.EscalationFor(ctx, approvalID)
	if err != nil {
		return nil, err
	}
	escalated := esc != nil && esc.Escalated
	allowCall := esc != nil && d.Account != nil && d.Account.DeployUserInterruptCall(esc.ApprovalID)
	phoneBlocks := esc != nil && esc.PhoneBlocks
	callBlocks := len(calls) > 0 && !allowCall
	strict := len(working) == 0 && len(inFlight) == 0 && len(unreadableList) == 0 && !typing && !callBlocks
	relaxed := escalated && len(delivering) == 0 && len(unreadableList) == 0 && heldByOthers == 0 && !callBlocks
	queued := 0
	for _, a := range open {
		if a.Status == "queued" {
			queued++
		}
	}
	out := map[string]any{
		"safe":                     (strict || relaxed) && !phoneBlocks,
		"escalated":                escalated,
		"call_interrupt_allowed":   allowCall,
		"phone_blocks":             phoneBlocks,
		"waited_secs":              nil,
		"escalation_approval_id":   nil,
		"escalate_after_secs":      EscalateAfterSecs(),
		"delivering":               delivering,
		"calls":                    calls,
		"held_leases":              held,
		"owner":                    owner,
		"working":                  working,
		"in_flight":                inFlight,
		"unreadable":               unreadableList,
		"blocked_waiting_for_user": blocked,
		"queued_assignments":       queued,
		"checked_at":               db.Now(),
	}
	if esc != nil {
		out["waited_secs"] = esc.WaitedSecs
		out["escalation_approval_id"] = esc.ApprovalID
	}
	return out, nil
}
