package main

import (
	"context"
	"log/slog"
	"reflect"
	"sort"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/loginprompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type turnInputs struct {
	Start      turnports.Starter
	Stop       turnports.Stopper
	Interrupts turnports.Interrupter
	Prompts    turnports.Prompter
	Slash      turnports.Compactor
	Locked     turnports.LockedSender
	Hosts      loginprompt.HostGate
	Limits     turnclose.LimitClearer
	Watchdogs  lateproof.Watchdogs
	Identities loginprompt.KnownIdentities
	HostEvents loginprompt.HostEvents
	AuthPush   loginprompt.AuthPush
	Recheck    loginprompt.Recheck
	AgyAuth    loginprompt.AgyAuth
}

var pendingTurnInputs = map[string]string{}

type lifecycleTurnWiring struct {
	in        turnInputs
	control   *turnports.Control
	warmTurns *turnports.KeepWarm
	turnClose *turnclose.Services
	logins    *loginprompt.Service
	loginNeed *loginprompt.Registry
	lateHost  *lateproof.AppHost
	lateProof *lateproof.Service
	windows   *keepwarm.Windows
	ledger    *cacheclock.Clock
	keepWarm  *keepwarm.Service
	warmTick  *keepwarm.Runner
}

type turnShared struct {
	Windows  *keepwarm.Windows
	Ledger   *cacheclock.Clock
	KeepWarm *keepwarm.Service
	Runner   *keepwarm.Runner
	Late     *lateproof.Service
}

func (w *lifecycleTurnWiring) shared() turnShared {
	return turnShared{Windows: w.windows, Ledger: w.ledger, KeepWarm: w.keepWarm, Runner: w.warmTick, Late: w.lateProof}
}

func wireLifecycleTurn(c *core) error {
	w := &c.lcTurn
	slots, rt := turnSlots{c}, rtSlots{c}
	control, err := turnports.NewControl(turnports.ControlDeps{Mode: c.rt.Mode, Start: slots, Stop: slots, Interrupts: slots, Prompts: slots, Slash: slots})
	if err != nil {
		return err
	}
	warmTurns, err := turnports.NewKeepWarm(turnports.KeepWarmDeps{Control: control, Locks: c.rt.BotLock, Store: c.store, Locked: slots})
	if err != nil {
		return err
	}
	w.loginNeed = loginprompt.NewRegistry()
	logins, err := loginprompt.New(loginprompt.Deps{Store: c.store, Registry: w.loginNeed, Hosts: slots, Identities: slots, Events: slots, Push: slots, Recheck: slots, Agy: slots, Tasks: c.rt.BgTasks, Lifetime: c.lifetime()})
	if err != nil {
		return err
	}
	w.logins = logins
	turnClose, err := turnclose.NewServices(turnclose.ServicesDeps{Mode: c.rt.Mode, Store: c.store, Fences: slots, Logins: logins, Limits: slots})
	if err != nil {
		return err
	}
	lateHost, err := lateproof.NewHost(lateproof.HostDeps{Store: c.store, Plain: rt, Styled: rt, Files: c.rt.LocalFS, Parser: rt, Turns: rt, Watchdogs: slots})
	if err != nil {
		return err
	}
	w.control, w.warmTurns, w.turnClose, w.lateHost = control, warmTurns, turnClose, lateHost
	w.lateProof = lateproof.New(lateproof.Deps{Store: c.store, Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Host: turnLateHost{AppHost: lateHost, c: c}})
	w.windows = keepwarm.NewWindows(c.rt.Clock)
	w.ledger = cacheclock.New(w.windows, c.rt.Clock)
	w.ledger.PromptCache().SetPricer(func(model string) (float64, float64, bool) {
		if t, ok := openai.FindPriceTable(model); ok {
			return float64(t.Input) / 1e6, float64(t.CacheRead) / float64(t.Input), true
		}
		input, _, ok := claudeapi.PricePerMTok(model)
		return input, claudeapi.CacheReadMultiplier(model), ok
	})
	w.keepWarm = keepwarm.New(keepwarm.Deps{DB: c.rt.DBContext, Turns: warmTurns, Messages: rt, Events: rt, Clock: c.rt.Clock, Windows: w.windows, Ledger: w.ledger, Quota: idleCompactQuota{c},
		WorkModeOff: func(ctx context.Context, projectID string, stillDue func(context.Context) error) error {
			return apicore.SetWorkModeIf(ctx, &c.api.runtime, projectID, false, stillDue)
		}})
	w.warmTick = keepwarm.NewRunner(c.rt.Clock, c.rt.BgTasks, c.state.Shutdown(), w.keepWarm.Sweep)
	c.lcObs.peers.bindTurn(w.ledger, w.keepWarm)
	c.rt.TurnControl = control
	c.rt.TurnClose = turnClose
	c.recover = append(c.recover,
		step{order: 70, name: "keepwarm rearm_windows", run: w.rearmWindows},
		step{order: 110, name: "lateproof recover", run: w.recoverLateProof},
	)
	c.loops = append(c.loops,
		loop{name: "keep-warm", run: w.runKeepWarm},
		loop{name: "late-proof-sweep", restartable: true, run: w.runLateProofSweep},
	)
	return nil
}

type turnLateHost struct {
	*lateproof.AppHost
	c *core
}

var _ lateproof.Host = turnLateHost{}

func (h turnLateHost) BoxEmpty(kind, screen, text string) bool {
	send := h.c.lcSend.send
	return send != nil && send.Recognizers().BoxStateWithin(kind, screen, composer.TypedTail(text)) == composer.BoxEmpty
}

func (w *lifecycleTurnWiring) rearmWindows(ctx context.Context) error {
	n, err := w.keepWarm.RearmWindows(ctx)
	if n > 0 {
		slog.Info("re-armed keep-warm windows after restart", "n", n)
	}
	return err
}

func (w *lifecycleTurnWiring) recoverLateProof(ctx context.Context) error {
	n, err := w.lateProof.RecoverAtStartup(ctx)
	if n > 0 {
		slog.Info("re-armed late delivery proof watchers after restart", "n", n)
	}
	return err
}

func every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func loopLife(name string) func() {
	slog.Info("background loop started", "loop", name)
	return func() { slog.Info("background loop stopped", "loop", name) }
}

func (w *lifecycleTurnWiring) runKeepWarm(ctx context.Context) {
	defer loopLife("keep-warm")()
	every(ctx, keepwarm.TickEvery, w.warmTick.Tick)
}

func (w *lifecycleTurnWiring) runLateProofSweep(ctx context.Context) {
	defer loopLife("late-proof-sweep")()
	t := time.NewTicker(lateproof.SweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, _, err := w.lateProof.Sweep(ctx); err != nil {
				slog.Warn("late delivery proof cleanup failed; a later sweep will retry", "error", err)
			}
		}
	}
}

func (w *lifecycleTurnWiring) openInputs() []string {
	var open []string
	v := reflect.ValueOf(w.in)
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.IsNil() || isTypedNil(f) {
			open = append(open, v.Type().Field(i).Name)
		}
	}
	sort.Strings(open)
	return open
}

func (w *lifecycleTurnWiring) inputProblems() []string {
	var problems []string
	open := map[string]bool{}
	for _, name := range w.openInputs() {
		open[name] = true
		if _, ok := pendingTurnInputs[name]; !ok {
			problems = append(problems, "lcTurn.in."+name+" 是 nil，也沒登記在 pendingTurnInputs")
		}
	}
	v := reflect.ValueOf(w.in)
	for i := 0; i < v.NumField(); i++ {
		if isTypedNil(v.Field(i)) {
			problems = append(problems, "lcTurn.in."+v.Type().Field(i).Name+" 接到 typed nil（nil 指標包成介面），呼叫時一律當未接；請接真的實例或保持 nil")
		}
	}
	t := reflect.TypeOf(w.in)
	for name, owner := range pendingTurnInputs {
		if _, ok := t.FieldByName(name); !ok {
			problems = append(problems, "pendingTurnInputs 登記了不存在的欄位 "+name)
		} else if !open[name] {
			problems = append(problems, "lcTurn.in."+name+" 已接上，請把它從 pendingTurnInputs 移除（原登記 "+owner+"）")
		}
	}
	return problems
}

func wiredInput(v any) bool {
	return v != nil && !isTypedNil(reflect.ValueOf(&v).Elem())
}

func unwiredTurn(what string) error {
	return ports.NewPortError(ports.PortUnavailable, what+" is not wired")
}

type turnSlots struct{ c *core }

func (s turnSlots) in() *turnInputs { return &s.c.lcTurn.in }

func (s turnSlots) StartBot(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	if f := s.in().Start; wiredInput(f) {
		return f.StartBot(ctx, bot)
	}
	return "", unwiredTurn("start")
}

func (s turnSlots) StopBot(ctx context.Context, bot ports.BotID) (bool, error) {
	if f := s.in().Stop; wiredInput(f) {
		return f.StopBot(ctx, bot)
	}
	return false, unwiredTurn("stop")
}

func (s turnSlots) InterruptTurn(ctx context.Context, bot ports.BotID, expect *ports.TurnID) error {
	if f := s.in().Interrupts; wiredInput(f) {
		return f.InterruptTurn(ctx, bot, expect)
	}
	return unwiredTurn("interrupt")
}

func (s turnSlots) Prompt(ctx context.Context, bot, text, crid string) (ports.PromptOut, error) {
	if f := s.in().Prompts; wiredInput(f) {
		return f.Prompt(ctx, bot, text, crid)
	}
	return ports.PromptOut{}, unwiredTurn("prompt")
}

func (s turnSlots) PromptExpectRun(ctx context.Context, bot, text, crid, run string) (ports.PromptOut, error) {
	if f := s.in().Prompts; wiredInput(f) {
		return f.PromptExpectRun(ctx, bot, text, crid, run)
	}
	return ports.PromptOut{}, unwiredTurn("prompt")
}

func (s turnSlots) PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	if f := s.in().Prompts; wiredInput(f) {
		return f.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, relay, sendNow, clearDraft)
	}
	return ports.PromptOut{}, unwiredTurn("prompt")
}

func (s turnSlots) Compact(ctx context.Context, bot string, run *string) (prompt.LoginOut, error) {
	if f := s.in().Slash; wiredInput(f) {
		return f.Compact(ctx, bot, run)
	}
	return prompt.LoginOut{}, unwiredTurn("compact")
}

func (s turnSlots) PromptExpectRunLocked(ctx context.Context, g ports.BotLockGuard, bot, text, crid, run string) (ports.PromptOut, error) {
	if f := s.in().Locked; wiredInput(f) {
		return f.PromptExpectRunLocked(ctx, g, bot, text, crid, run)
	}
	return ports.PromptOut{}, unwiredTurn("locked prompt")
}

func (s turnSlots) CompactLocked(ctx context.Context, g ports.BotLockGuard, bot string, run *string) (prompt.LoginOut, error) {
	if f := s.in().Locked; wiredInput(f) {
		return f.CompactLocked(ctx, g, bot, run)
	}
	return prompt.LoginOut{}, unwiredTurn("locked compact")
}

func (s turnSlots) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if f := s.in().Hosts; wiredInput(f) {
		return f.Fence(ctx, host)
	}
	return nil, unwiredTurn("host fence")
}

func (s turnSlots) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	if f := s.in().Hosts; wiredInput(f) {
		return f.RunIfCurrent(ctx, fence, fn)
	}
	return false, unwiredTurn("host gate")
}

func (s turnSlots) IdentityKnown(host, identity string) bool {
	f := s.in().Identities
	return wiredInput(f) && f.IdentityKnown(host, identity)
}

func (s turnSlots) HostChanged(ctx context.Context, fence ports.HostFence) {
	if f := s.in().HostEvents; wiredInput(f) {
		f.HostChanged(ctx, fence)
		return
	}
	slog.Warn("host_changed is not wired; snapshot not pushed", "host", fence.HostID)
}

func (s turnSlots) SpawnAuthPush(ctx context.Context, host, kind, identity string) {
	if f := s.in().AuthPush; wiredInput(f) {
		f.SpawnAuthPush(ctx, host, kind, identity)
	}
}

func (s turnSlots) ClearAuthPush(host, kind, identity string) {
	if f := s.in().AuthPush; wiredInput(f) {
		f.ClearAuthPush(host, kind, identity)
	}
}

func (s turnSlots) ClearAuthPushAllKinds(host, identity string) {
	if f := s.in().AuthPush; wiredInput(f) {
		f.ClearAuthPushAllKinds(host, identity)
	}
}

func (s turnSlots) RecheckIdentityLogin(ctx context.Context, host, identity string, fence ports.HostFence) {
	if f := s.in().Recheck; wiredInput(f) {
		f.RecheckIdentityLogin(ctx, host, identity, fence)
	}
}

func (s turnSlots) OnTurnAuthFailure(ctx context.Context, bot db.Bot, fence ports.HostFence) {
	if f := s.in().AgyAuth; wiredInput(f) {
		f.OnTurnAuthFailure(ctx, bot, fence)
		return
	}
	slog.Warn("agy auth is not wired; logout not recorded", "bot", bot.Name)
}

func (s turnSlots) ClearLimitHitForBot(ctx context.Context, bot db.Bot) error {
	if f := s.in().Limits; wiredInput(f) {
		return f.ClearLimitHitForBot(ctx, bot)
	}
	return unwiredTurn("limit clearer")
}

func (s turnSlots) ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	if f := s.in().Watchdogs; wiredInput(f) {
		f.ArmStall(ctx, run, bot, turn)
		return
	}
	slog.Warn("stall watchdog is not wired; not armed", "run", run, "turn", turn)
}

func (s turnSlots) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	if f := s.in().Watchdogs; wiredInput(f) {
		f.ArmProgress(ctx, run, bot, turn)
		return
	}
	slog.Warn("progress watchdog is not wired; not armed", "run", run, "turn", turn)
}

type rtSlots struct{ c *core }

func (p rtSlots) PortMode() ports.Mode { return p.c.rt.Mode }

func (r rtSlots) ReadRunPane(ctx context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	if p := r.c.rt.RunPaneReader; p != nil {
		return p.ReadRunPane(ctx, bot, session, pane, source, lines)
	}
	return nil, unwiredTurn("run pane reader")
}

func (r rtSlots) ReadStyledRunPane(ctx context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	if p := r.c.rt.StyledPaneReader; p != nil {
		return p.ReadStyledRunPane(ctx, bot, session, pane, source, lines)
	}
	return nil, unwiredTurn("styled run pane reader")
}

func (r rtSlots) parser() ports.CaptureParser { return r.c.rt.CaptureParser }

func (r rtSlots) StillBusy(screen string) bool {
	return r.parser() != nil && r.parser().StillBusy(screen)
}

func (r rtSlots) AwaitsInput(screen string) bool {
	return r.parser() != nil && r.parser().AwaitsInput(screen)
}

func (r rtSlots) ExtractReply(screen string) (string, bool) {
	if p := r.parser(); p != nil {
		return p.ExtractReply(screen)
	}
	return "", false
}

func (r rtSlots) NoiseLine(line string) bool {
	return r.parser() != nil && r.parser().NoiseLine(line)
}

func (r rtSlots) Activity(screen string) (string, bool) {
	if p := r.parser(); p != nil {
		return p.Activity(screen)
	}
	return "", false
}

func (r rtSlots) AppendSystemMessage(ctx context.Context, bot ports.BotID, content string) error {
	if m := r.c.rt.SystemMessages; m != nil {
		return m.AppendSystemMessage(ctx, bot, content)
	}
	return unwiredTurn("system messages")
}

func (r rtSlots) AppendSystemMessageIdempotent(ctx context.Context, bot ports.BotID, content string, key *string) error {
	if m := r.c.rt.SystemMessages; m != nil {
		return m.AppendSystemMessageIdempotent(ctx, bot, content, key)
	}
	return unwiredTurn("system messages")
}

func (r rtSlots) Publish(ctx context.Context, event ports.TurnEvent) error {
	if p := r.c.rt.TurnEvents; p != nil {
		return p.Publish(ctx, event)
	}
	return unwiredTurn("turn events")
}

func (r rtSlots) TurnChanged(ctx context.Context, turn ports.TurnID) error {
	if p := r.c.rt.TurnEvents; p != nil {
		return p.TurnChanged(ctx, turn)
	}
	return unwiredTurn("turn events")
}

func (r rtSlots) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	if p := r.c.rt.EventSink; p != nil {
		return p.Emit(ctx, event)
	}
	return 0, unwiredTurn("event sink")
}

func (r rtSlots) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if p := r.c.rt.EventSink; p != nil {
		return p.BotStatusChanged(ctx, bot)
	}
	return unwiredTurn("event sink")
}

func (r rtSlots) CurrentSeq() ports.EventSeq {
	if p := r.c.rt.EventSink; p != nil {
		return p.CurrentSeq()
	}
	return 0
}
