package start

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type restartWorld struct {
	jobs         map[ports.RunID]uint32
	jobsUnread   bool
	intents      map[string]string
	intentSeq    int
	intentErr    error
	beforeStop   func()
	hostGen      uint64
	beforeGrace  func()
	stopErr      error
	alive        bool
	maint        *ports.LcError
	shares       map[string]string
	woke         bool
	wakeErr      error
	wakeHook     func()
	childArgsErr error
	handedOff    error
	staged       []string
	revoke       func(turn ports.TurnID) (bool, error)
}

func newRestartWorld() *restartWorld {
	return &restartWorld{jobs: map[ports.RunID]uint32{}, intents: map[string]string{}, shares: map[string]string{}}
}

func (w *world) Refresh(context.Context, db.Run, string) bool { return !w.rw.jobsUnread }
func (w *world) Known(run ports.RunID) (uint32, bool) {
	n, ok := w.rw.jobs[run]
	return n, ok
}

func (w *world) PrepareIntent(_ context.Context, bot ports.BotID, _ string, _ map[string]any, ttl int64) (string, error) {
	if w.rw.intentErr != nil {
		return "", w.rw.intentErr
	}
	w.rw.intentSeq++
	id := fmt.Sprintf("intent-%d", w.rw.intentSeq)
	w.rw.intents[id] = fmt.Sprintf("prepared:%d", ttl)
	return id, nil
}
func (w *world) CompleteIntent(_ context.Context, id string) error {
	w.rw.intents[id] = "complete"
	return nil
}
func (w *world) AbandonIntent(_ context.Context, id, _ string) error {
	w.rw.intents[id] = "abandon"
	return nil
}
func (w *world) FailIntent(_ context.Context, id, _ string) error {
	w.rw.intents[id] = "fail"
	return nil
}

func (w *world) BeginHold(bot ports.BotID) func() {
	w.log("hold:" + bot)
	return func() { w.log("unhold:" + bot) }
}

func (w *world) stopActive(ctx context.Context, botID ports.BotID, idleOnly bool) (bool, error) {
	if w.rw.beforeStop != nil {
		w.rw.beforeStop()
	}
	if w.rw.stopErr != nil {
		return false, w.rw.stopErr
	}
	var stopped bool
	err := w.store.Write(ctx, func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, botID)
		if err != nil || run == nil {
			return err
		}
		if idleOnly && run.AgentStatus != "idle" {
			return conflict("no_longer_idle", map[string]any{"bot_id": botID})
		}
		m, err := runstate.Transition(ctx, q, run.ID, runstate.Live, "stopped", nil)
		stopped = m == runstate.Applied
		return err
	})
	return stopped, err
}

func (w *world) StopForRestartLocked(ctx context.Context, g ports.BotLockGuard, _ *ports.HostFence) (bool, error) {
	w.log("stop_for_restart")
	return w.stopActive(ctx, g.BotID(), false)
}
func (w *world) StopForRestartIfIdleLocked(ctx context.Context, g ports.BotLockGuard, _ ports.JobsRule, _ *ports.HostFence) (bool, error) {
	w.log("stop_for_restart_if_idle")
	return w.stopActive(ctx, g.BotID(), true)
}
func (w *world) RunAlive(context.Context, db.Run) bool { return w.rw.alive }
func (w *world) FailInFlight(_ context.Context, run ports.RunID, _ string) error {
	w.log("fail_in_flight:" + run)
	return nil
}
func (w *world) TurnUnwritable(_ context.Context, _ ports.BotID, _ ports.RunID, _ string, cause error) error {
	return cause
}
func (w *world) BackToRunning(ctx context.Context, run ports.RunID) {
	w.log("back_to_running:" + run)
	_ = w.store.Write(ctx, func(q db.CoreConn) error {
		_, err := runstate.Transition(ctx, q, run, []string{"stopping"}, "running", nil)
		return err
	})
}
func (w *world) MarkRunExited(ctx context.Context, run ports.RunID, _ string) {
	w.log("exited:" + run)
	_ = w.store.Write(ctx, func(q db.CoreConn) error {
		_, err := runstate.Transition(ctx, q, run, runstate.Live, "exited", nil)
		return err
	})
}

func (w *world) ClientForRun(context.Context, db.Run) (HerdrClient, *ports.HostFence, error) {
	return w.sw.herdr, &ports.HostFence{HostID: "local", Generation: 1}, nil
}
func (w *world) ExecutionTarget(_ context.Context, _ HerdrClient, run db.Run, _ db.Bot) (string, error) {
	return str(run.PaneID), nil
}
func (w *world) ChildArgs(_ context.Context, bot db.Bot, _ string) ([]string, error) {
	if w.rw.childArgsErr != nil {
		return nil, w.rw.childArgsErr
	}
	return append(setup.PermissionArgs(bot.Kind, bot.AutoApprove != 0, false), botArgs(bot)...), nil
}
func (w *world) SpawnAdoptedCapture(run ports.RunID, _ ports.BotID) { w.log("capture:" + run) }

func (w *world) RecordRetirementGrace(_ context.Context, bot ports.BotID) error {
	w.log("grace:" + bot)
	if w.rw.beforeGrace != nil {
		w.rw.beforeGrace()
	}
	return nil
}
func (w *world) HoldAfterNameTaken(_ context.Context, bot ports.BotID, agent string) error {
	w.log("name_taken_hold:" + agent)
	return nil
}
func (w *world) ClearRetirementGrace(_ context.Context, bot ports.BotID) error {
	w.log("grace_cleared:" + bot)
	return nil
}
func (w *world) ClearAfterSuccessfulRestart(_ context.Context, bot ports.BotID) error {
	w.log("name_taken_cleared:" + bot)
	return nil
}

func (w *world) CheckSameText(context.Context, db.Turn, string, *string) error { return nil }
func (w *world) AnswerForTurn(_ context.Context, t db.Turn) (ports.PromptOut, error) {
	return ports.PromptOut{TurnID: t.ID, Delivery: t.Status}, nil
}
func (w *world) MaintenanceRefusal(context.Context) *ports.LcError { return w.rw.maint }
func (w *world) QueueInsertError(_, _ string, err error) *ports.LcError {
	return conflict("queue_insert", map[string]any{"error": err.Error()})
}
func (w *world) PublishPromptMessage(_ context.Context, _, msg string) { w.log("publish:" + msg) }
func (w *world) ComposeReply(text string, _ *string) string            { return text }
func (w *world) PromptFromAPI(_ context.Context, bot, _, _ string, _ []string, _ Relay, queue bool) (ports.PromptOut, error) {
	w.log(fmt.Sprintf("prompt_from_api:%v", queue))
	return ports.PromptOut{Delivery: "sent"}, nil
}
func (w *world) PromptFromShareWithToken(_ context.Context, _, _, _ string, _ []string, _ Relay, _ bool, token string) (ports.PromptOut, error) {
	w.log("prompt_from_share:" + token)
	return ports.PromptOut{Delivery: "sent"}, nil
}

func (w *world) ResolveAttachments(context.Context, ports.BotID, []string) ([]Attachment, error) {
	return nil, nil
}
func (w *world) DeliverText(text string, _ []Attachment) string { return text }
func (w *world) BindAttachmentsTx(context.Context, db.CoreConn, string, []Attachment) error {
	return nil
}
func (w *world) ResolveShareToken(_ context.Context, token string) (*string, error) {
	if b, ok := w.rw.shares[token]; ok {
		return &b, nil
	}
	return nil, nil
}
func (w *world) TouchShare(_ context.Context, bot ports.BotID)                                { w.log("touch_share:" + bot) }
func (w *world) IngestUserPrompt(context.Context, Relay, ports.BotID, string, string, string) {}
func (w *world) AgyImagesBegin(context.Context, ports.BotID, string, string) error            { return nil }
func (w *world) IdleSleepWakeLocked(context.Context, ports.BotID, string) (bool, error) {
	if w.rw.wakeHook != nil {
		w.rw.wakeHook()
	}
	return w.rw.woke, w.rw.wakeErr
}

func (h *fakeHerdr) AgentSendKeys(target string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("agent.send_keys", map[string]any{"target": target, "keys": keys}); err != nil {
		return err
	}
	if h.stubborn || !slices.Contains(keys, "ctrl+c") {
		return nil
	}
	h.agents = slices.DeleteFunc(h.agents, func(a *fakeAgent) bool { return a.pane == target || a.name == target })
	return nil
}

func (h *fakeHerdr) PaneGet(pane string) (*herdr.PaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("pane.get", map[string]any{"pane_id": pane}); err != nil {
		return nil, err
	}
	ws, tab := h.paneLoc(pane)
	if ws == "" {
		return nil, nil
	}
	info := &herdr.PaneInfo{PaneID: pane, WorkspaceID: ws, TabID: tab}
	for _, a := range h.agents {
		if a.pane == pane {
			kind := a.kind
			info.Agent = &kind
		}
	}
	return info, nil
}

func (e *env) autoClock() {
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
			if clock.Waiters() > 0 {
				clock.Advance(time.Second)
			}
		}
	}()
	e.t.Cleanup(func() {
		close(done)
		<-stopped
	})
}
