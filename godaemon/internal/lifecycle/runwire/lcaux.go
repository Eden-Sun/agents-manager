package runwire

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type InboxPusher struct{ B *Base }

var _ lcaux.InboxPusher = InboxPusher{}

func (p InboxPusher) PushInbox(ctx context.Context, eventKey, kind string, assignmentID, botID, turnID *string, payload map[string]any) error {
	_, _, err := supervisorinbox.PushInbox(ctx, p.B.Store, eventKey, kind, assignmentID, botID, turnID, payload)
	return err
}

type AlertClassifier struct{}

var _ lcaux.AlertScreenClassifier = AlertClassifier{}

func (AlertClassifier) HeldMessagePromptStart(screen string) (int, bool) {
	return tuiprompts.HeldMessagePromptStart(screen)
}

func (AlertClassifier) HasColdResumeChoice(screen string) bool {
	_, ok := tuiprompts.ColdResumeChoice(screen)
	return ok
}

func (AlertClassifier) DaemonDismissesSurvey() bool { return tuiprompts.DaemonDismissesSurvey() }

func (AlertClassifier) IsFeedbackSurvey(screen string) bool {
	return tuiprompts.IsFeedbackSurvey(screen)
}

func (AlertClassifier) IsSwitchModelDialog(screen string) bool {
	return tuiprompts.IsSwitchModelDialog(screen)
}

type AlertDelivery struct{ B *Base }

var _ lcaux.AlertDeliveryPort = AlertDelivery{}

func (d AlertDelivery) PromptRelayedQueueable(ctx context.Context, botID, text, crid string, relayFrom *string, queueClass string) (ports.PromptOut, error) {
	o, err := use(d.B.Peers.Prompt)
	if err != nil {
		return ports.PromptOut{}, err
	}
	return o.PromptRelayedQueueable(ctx, botID, text, crid, relayFrom, ports.QueueClass(queueClass))
}

func (b *Base) AlertDeps(state *lcaux.AlertState) lcaux.AlertDeps {
	return lcaux.AlertDeps{
		Store:      b.Store,
		State:      state,
		Clock:      b.RT.Clock,
		Herdr:      b.RT.HerdrPort,
		HostRun:    LateHostRuntime{B: b},
		Delivery:   AlertDelivery{B: b},
		Classifier: AlertClassifier{},
	}
}

func (b *Base) ServicesDeps() lcaux.ServicesDeps {
	return lcaux.ServicesDeps{Store: b.Store, Herdr: b.RT.HerdrPort, HostRun: LateHostRuntime{B: b}, HostExec: b.RT.HostExec}
}

type DefaultConnected struct{ v *atomic.Bool }

func (d *DefaultConnected) Get() bool { return d.v.Load() }

type DefaultSessionHost struct {
	B         *Base
	Connected *DefaultConnected
}

var _ lcaux.DefaultSessionHost = DefaultSessionHost{}

func (h DefaultSessionHost) SetDefaultConnected(ctx context.Context, connected bool) {
	if h.Connected.v.Swap(connected) != connected {
		if f := h.B.Peers.EmitDaemonStatus; f != nil {
			f(ctx)
		}
	}
}

func (h DefaultSessionHost) WatchPaneOnSession(ctx context.Context, host, session, paneID string) {
	if f := h.B.Peers.WatchPane; f != nil {
		f(ctx, host, session, paneID)
	}
}

func (h DefaultSessionHost) UnwatchPaneOnSession(ctx context.Context, host, session, paneID string) {
	if f := h.B.Peers.UnwatchPane; f != nil {
		f(ctx, host, session, paneID)
	}
}

func (h DefaultSessionHost) ScheduleCodexNoticeCapture(botID, runID string) {
	if f := h.B.Peers.ScheduleCodexNoticeCapture; f != nil {
		f(botID, runID)
	}
}

func (h DefaultSessionHost) MarkRunExited(ctx context.Context, runID, reason string) {
	h.B.markRunExited(ctx, runID, reason)
}

func (h DefaultSessionHost) ClaudeWorkingReport(ctx context.Context, run db.Run) lcaux.ClaudeWorkingState {
	if f := h.B.Peers.ClaudeWorkingReport; f != nil {
		return f(ctx, run)
	}
	return lcaux.ClaudeWorkingUnknown
}

type DefaultSessionProjection struct{ B *Base }

var _ lcaux.DefaultSessionProjection = DefaultSessionProjection{}

func (p DefaultSessionProjection) CreateImportedBot(ctx context.Context, projectID, botID, agentName, kind string, pickName func(map[string]struct{}) string) (string, error) {
	if f := p.B.Peers.CreateImportedBot; f != nil {
		return f(ctx, projectID, botID, agentName, kind, pickName)
	}
	return "", ErrNotWired
}

type DefaultSessionHerdr struct{ B *Base }

var _ lcaux.DefaultSessionHerdr = DefaultSessionHerdr{}

func (h DefaultSessionHerdr) inner() (lcaux.DefaultSessionHerdr, error) {
	if h.B.Peers.DefaultHerdr == nil {
		return nil, ErrNotWired
	}
	if in := h.B.Peers.DefaultHerdr(); in != nil {
		return in, nil
	}
	return nil, ErrNotWired
}

func (h DefaultSessionHerdr) Ping(ctx context.Context) error {
	in, err := h.inner()
	if err != nil {
		return err
	}
	return in.Ping(ctx)
}

func (h DefaultSessionHerdr) AgentList(ctx context.Context) ([]herdr.AgentInfo, error) {
	in, err := h.inner()
	if err != nil {
		return nil, err
	}
	return in.AgentList(ctx)
}

func (h DefaultSessionHerdr) AgentGet(ctx context.Context, target string) (*herdr.AgentInfo, error) {
	in, err := h.inner()
	if err != nil {
		return nil, err
	}
	return in.AgentGet(ctx, target)
}

func (b *Base) DefaultSessionDeps(isolated bool, connected *DefaultConnected) lcaux.DefaultSessionDeps {
	return lcaux.DefaultSessionDeps{
		Isolated:    isolated,
		DefaultSync: b.State.DefaultSync,
		BotLock:     b.RT.BotLock,
		Store:       b.Store,
		Clock:       b.RT.Clock,
		Herdr:       DefaultSessionHerdr{B: b},
		Projection:  DefaultSessionProjection{B: b},
		Host:        DefaultSessionHost{B: b, Connected: connected},
		Sink:        LateEvents{B: b},
	}
}

type RunOverlay struct{ B *Base }

var _ lcaux.RunOverlayProvider = RunOverlay{}

func (o RunOverlay) ComposerWarning(runID string) bool {
	return o.B.Peers.ComposerWarning != nil && o.B.Peers.ComposerWarning(runID)
}

func (o RunOverlay) AgyWaiting(statusJSON *string, runID string, onScreen uint32) any {
	if f := o.B.Peers.AgyWaiting; f != nil {
		return f(statusJSON, runID, onScreen)
	}
	return nil
}

func (o RunOverlay) HookDetails(runID string) (any, any) {
	if f := o.B.Peers.HookDetails; f != nil {
		return f(runID)
	}
	return nil, nil
}

func (o RunOverlay) BlockedReason(runID string) any {
	if f := o.B.Peers.BlockedReason; f != nil {
		return f(runID)
	}
	return nil
}

func (o RunOverlay) PromptSuggestion(runID string, status *string) any {
	if f := o.B.Peers.PromptSuggestion; f != nil {
		return f(runID, status)
	}
	return nil
}

func (o RunOverlay) CompactingSince(runID string, now time.Time) any {
	t, err := use(o.B.Peers.Compacting)
	if err != nil {
		return nil
	}
	if s := t.JSONAt(runID, now); s != nil {
		return *s
	}
	return nil
}

func (o RunOverlay) TurnErrorKind(turnError string) *string {
	if f := o.B.Peers.TurnErrorKind; f != nil {
		return f(turnError)
	}
	return nil
}
