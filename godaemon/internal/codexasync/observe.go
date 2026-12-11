package codexasync

import (
	"context"
	"errors"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

type LiveSessions interface {
	LiveSession(ctx context.Context, run db.Run, pane string) (string, bool)
}

type Rollouts interface {
	LocalTail(ctx context.Context, bot db.Bot, session string) (string, bool)
	RemotePending(ctx context.Context, bot db.Bot, run db.Run, host, session string) ([]AsyncQuestion, bool)
}

type Deps struct {
	Store         *db.CoreStore
	Panes         ports.RunPaneReader
	Sessions      LiveSessions
	Rollouts      Rollouts
	Tasks         ports.BgTasks
	EmitBotStatus func(ctx context.Context, bot string)
}

type Observer struct {
	d        Deps
	ctx      context.Context
	mu       sync.Mutex
	reasons  map[string]string
	inFlight map[string]bool
}

func New(ctx context.Context, d Deps) (*Observer, error) {
	if d.Store == nil || d.Panes == nil || d.Sessions == nil || d.Rollouts == nil || d.Tasks == nil || d.EmitBotStatus == nil {
		return nil, errors.New("codexasync: missing dependency")
	}
	return &Observer{d: d, ctx: ctx, reasons: map[string]string{}, inFlight: map[string]bool{}}, nil
}

func (o *Observer) SetReason(runID string, text *string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if text == nil {
		_, had := o.reasons[runID]
		delete(o.reasons, runID)
		return had
	}
	prev, had := o.reasons[runID]
	o.reasons[runID] = *text
	return !had || prev != *text
}

func (o *Observer) Reason(runID string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.reasons[runID]
	return r, ok
}

func (o *Observer) Forget(runID string) {
	o.mu.Lock()
	delete(o.reasons, runID)
	o.mu.Unlock()
}

func (o *Observer) RetainRuns(active []string) {
	keep := make(map[string]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for id := range o.reasons {
		if !keep[id] {
			delete(o.reasons, id)
		}
	}
}

func (o *Observer) bot(ctx context.Context, id string) (*db.Bot, string, bool) {
	var bot *db.Bot
	var host string
	err := o.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, id); err != nil || bot == nil {
			return err
		}
		host, err = db.BotHost(ctx, q, id)
		return err
	})
	return bot, host, err == nil && bot != nil
}

func (o *Observer) host(ctx context.Context, botID string) (string, bool) {
	var host string
	err := o.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err == nil
}

func (o *Observer) read(ctx context.Context, run db.Run, pane string) (string, bool) {
	text, err := o.d.Panes.ReadRunPane(ctx, ports.BotID(run.BotID), (*ports.SessionID)(run.HerdrSession), pane, ports.PaneReadVisible, 200)
	if err != nil || text == nil {
		return "", false
	}
	return *text, true
}

func (o *Observer) live(ctx context.Context, run db.Run, pane string) *string {
	if s, ok := o.d.Sessions.LiveSession(ctx, run, pane); ok {
		return &s
	}
	return nil
}

func (o *Observer) Snapshot(ctx context.Context, bot db.Bot, run db.Run) (snap *Snapshot, ok bool) {
	if bot.Kind != "codex" || run.PaneID == nil || trim(*run.PaneID) == "" {
		return nil, false
	}
	pane := *run.PaneID
	text, ok := o.read(ctx, run, pane)
	if !ok {
		return nil, false
	}
	screen, open := ScreenOf(text)
	if !open {
		return nil, true
	}
	live := o.live(ctx, run, pane)
	session := live
	if session == nil && run.NativeSessionID != nil {
		if s := trim(*run.NativeSessionID); s != "" {
			session = &s
		}
	}
	var pending []AsyncQuestion
	if session != nil {
		pending = o.pendingFor(ctx, bot, run, *session)
	}
	host, ok := o.host(ctx, bot.ID)
	if !ok {
		return nil, false
	}
	if host != localHost {
		if text, ok = o.read(ctx, run, pane); !ok {
			return nil, false
		}
		if screen, open = ScreenOf(text); !open {
			return nil, true
		}
		if !samePtr(o.live(ctx, run, pane), live) {
			pending = nil
		}
	}
	questions := Resolve(pending, screen, text)
	if live == nil {
		for _, q := range questions {
			if !TitleIn(q.Title, text) {
				questions = []AsyncQuestion{}
				break
			}
		}
	}
	return &Snapshot{Screen: screen, Questions: questions}, true
}

func (o *Observer) pendingFor(ctx context.Context, bot db.Bot, run db.Run, session string) []AsyncQuestion {
	host, ok := o.host(ctx, bot.ID)
	if !ok {
		return nil
	}
	if host != localHost {
		qs, ok := o.d.Rollouts.RemotePending(ctx, bot, run, host, session)
		if !ok {
			return nil
		}
		return qs
	}
	log, ok := o.d.Rollouts.LocalTail(ctx, bot, session)
	if !ok {
		return nil
	}
	return PendingAsyncQuestions(log)
}

func (o *Observer) Observe(ctx context.Context, run db.Run) {
	if run.AgentStatus != "blocked" {
		return
	}
	bot, host, ok := o.bot(ctx, run.BotID)
	if !ok || bot.Kind != "codex" {
		return
	}
	if host != localHost {
		o.observeRemote(*bot, run)
		return
	}
	o.ObserveNow(ctx, *bot, run)
}

func (o *Observer) observeRemote(bot db.Bot, run db.Run) {
	o.mu.Lock()
	if o.inFlight[run.ID] {
		o.mu.Unlock()
		return
	}
	o.inFlight[run.ID] = true
	o.mu.Unlock()
	o.d.Tasks.Go(o.ctx, "codex async question remote observe", func(ctx context.Context) {
		defer func() {
			o.mu.Lock()
			delete(o.inFlight, run.ID)
			o.mu.Unlock()
		}()
		o.ObserveNow(ctx, bot, run)
	})
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (o *Observer) ObserveNow(ctx context.Context, bot db.Bot, run db.Run) {
	seen, ok := o.Snapshot(ctx, bot, run)
	if !ok {
		return
	}
	var current *db.Run
	if err := o.d.Store.Read(func(q db.CoreConn) (err error) {
		current, err = db.Fetch[db.Run](ctx, q, run.ID)
		return err
	}); err != nil || current == nil {
		return
	}
	if current.AgentStatus != "blocked" || current.State != run.State || !samePtr(current.PaneID, run.PaneID) || current.StartedAt != run.StartedAt {
		return
	}
	var reason *string
	if seen != nil {
		r := ReasonText(*seen)
		reason = &r
	}
	if o.SetReason(run.ID, reason) {
		o.d.EmitBotStatus(ctx, run.BotID)
	}
}
