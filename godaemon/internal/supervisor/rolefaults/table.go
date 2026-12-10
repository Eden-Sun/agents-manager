package rolefaults

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

var watched = []store.Role{store.RoleResponder, store.RolePatrol}

type QuotaView interface {
	QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) (string, error)
	QuotaStale(key ports.QuotaKey) bool
	QuotaReading(ctx context.Context, key ports.QuotaKey) (*quota.Quota, error)
}

type Deps struct {
	Store *db.CoreStore
	Panes ports.RunPaneReader
	Quota QuotaView
	Now   func() string
	Log   *slog.Logger
}

var ErrMissingDeps = errors.New("supervisor role faults: missing dependencies")

type Table struct {
	d  Deps
	mu sync.Mutex
	m  map[string]policy.RoleFault
}

func New(d Deps) (*Table, error) {
	var missing []string
	if d.Store == nil {
		missing = append(missing, "Store")
	}
	if d.Panes == nil {
		missing = append(missing, "Panes")
	}
	if d.Quota == nil {
		missing = append(missing, "Quota")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrMissingDeps, strings.Join(missing, ", "))
	}
	if d.Now == nil {
		d.Now = db.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Table{d: d, m: map[string]policy.RoleFault{}}, nil
}

func clone(f policy.RoleFault) policy.RoleFault {
	if f.FailedTurns != nil {
		turns := make(map[string]struct{}, len(f.FailedTurns))
		for id := range f.FailedTurns {
			turns[id] = struct{}{}
		}
		f.FailedTurns = turns
	}
	return f
}

func (t *Table) Snapshot(role string) (policy.RoleFault, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.m[role]
	return clone(f), ok
}

func (t *Table) Reason(role store.Role) *string {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.m[role.AsStr()]
	if !ok || f.Reason == nil {
		return nil
	}
	r := *f.Reason
	return &r
}

func (t *Table) View(role store.Role) health.RoleFaultView {
	f, ok := t.Snapshot(role.AsStr())
	if !ok {
		return health.RoleFaultView{}
	}
	return health.RoleFaultView{Reason: f.Reason, Since: f.Since, FailedTurns: len(f.FailedTurns), ProbeFailed: f.ProbeFailed}
}

func (t *Table) NoteNotifyRound(role string, failed map[string]struct{}, anyCompleted bool) {
	if !policy.IsWatched(role) || (len(failed) == 0 && !anyCompleted) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.m[role]
	before := len(f.FailedTurns)
	policy.NoteNotifyRound(&f, failed, anyCompleted)
	t.m[role] = f
	if !anyCompleted && len(f.FailedTurns) != before {
		t.d.Log.Warn("notify 回合沒完成", "role", role, "failures", len(f.FailedTurns))
	}
}

func (t *Table) Refresh(ctx context.Context) {
	for _, role := range watched {
		if ctx.Err() != nil {
			return
		}
		name := role.AsStr()
		if !t.isConfigured(ctx, role) {
			t.mu.Lock()
			delete(t.m, name)
			t.mu.Unlock()
			continue
		}
		probe := t.probeRole(ctx, role)
		t.mu.Lock()
		prev := t.m[name]
		next, _ := policy.Advance(prev, true, probe, t.d.Now())
		t.m[name] = next
		t.mu.Unlock()
		if !sameReason(prev.Reason, next.Reason) {
			if next.Reason != nil {
				t.d.Log.Warn("角色 bot 不可用", "role", name, "reason", *next.Reason)
			} else {
				t.d.Log.Info("角色 bot 恢復", "role", name)
			}
		}
	}
}

func sameReason(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (t *Table) isConfigured(ctx context.Context, role store.Role) bool {
	id, err := store.BotForRole(ctx, t.d.Store, role)
	return err != nil || id != nil
}

func (t *Table) probeRole(ctx context.Context, role store.Role) policy.Probe {
	id, err := store.BotForRole(ctx, t.d.Store, role)
	if err != nil || id == nil {
		return policy.ProbeUnavailable
	}
	var bot *db.Bot
	var run *db.Run
	if err := t.d.Store.Read(func(q db.CoreConn) error {
		var err error
		if bot, err = db.Fetch[db.Bot](ctx, q, *id); err != nil || bot == nil || bot.Kind != "claude" {
			return err
		}
		run, err = db.ActiveRun(ctx, q, *id)
		return err
	}); err != nil || bot == nil {
		return policy.ProbeUnavailable
	}
	if bot.Kind != "claude" || run == nil {
		return policy.ProbeLoggedIn
	}
	if run.PaneID == nil {
		return policy.ProbeUnavailable
	}
	screen, err := t.d.Panes.ReadRunPane(ctx, bot.ID, run.HerdrSession, *run.PaneID, ports.PaneReadVisible, 80)
	if err != nil || screen == nil {
		return policy.ProbeUnavailable
	}
	if !tuiprompts.IsNotLoggedInReply(*screen) {
		return policy.ProbeLoggedIn
	}
	blank, ok := t.quotaIsBlank(ctx, *bot)
	switch {
	case !ok:
		return policy.ProbeUnavailable
	case blank:
		return policy.ProbeLoggedOut
	}
	return policy.ProbeLoggedIn
}

func (t *Table) quotaIsBlank(ctx context.Context, bot db.Bot) (blank, ok bool) {
	var host string
	if err := t.d.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return false, false
	}
	base, err := t.d.Quota.QuotaBaseForHost(ctx, host, bot.Kind, bot.Identity)
	if err != nil {
		return false, false
	}
	key := quota.QuotaKey(host, base)
	if t.d.Quota.QuotaStale(key) {
		return true, true
	}
	q, err := t.d.Quota.QuotaReading(ctx, key)
	if err != nil {
		return false, false
	}
	return policy.QuotaBlank(false, q), true
}
