package sendwire

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type turnControl struct{ w *Wiring }

func (turnControl) PortMode() ports.Mode { return ports.ModeReplay }

func turnError(bot ports.BotID, err error) error {
	if err == nil {
		return nil
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return ports.NewTurnErrorCause(ports.TurnUnavailable, bot, err.Error(), err)
	}
	body := lc.Message
	if lc.Body != nil {
		if raw, jerr := json.Marshal(lc.Body); jerr == nil {
			body = string(raw)
		}
	}
	kind := ports.TurnFailed
	switch lc.Kind {
	case ports.LcNotFound:
		if lc.Message == "bot" {
			return ports.NewTurnErrorCause(ports.TurnBotNotFound, bot, "", err)
		}
		body = "not found: " + lc.Message
	case ports.LcNotFoundValue:
	case ports.LcConflict:
		kind = ports.TurnBusy
	case ports.LcUpstream, ports.LcUnavailable, ports.LcUncommitted:
		kind = ports.TurnUnavailable
	case ports.LcBad, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden:
		kind = ports.TurnInvalidRequest
	}
	return ports.NewTurnErrorCause(kind, bot, body, err)
}

func (t turnControl) StartBot(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	start := t.w.ext().StartBot
	if start == nil {
		return "", turnError(bot, unwired("start service"))
	}
	run, err := start(ctx, bot)
	return run, turnError(bot, err)
}

func (t turnControl) StopBot(ctx context.Context, bot ports.BotID, _ *string) error {
	s := t.w.ext().Stop
	if s == nil {
		return turnError(bot, unwired("stop service"))
	}
	_, err := s.StopBot(ctx, bot)
	return turnError(bot, err)
}

func (t turnControl) SendPrompt(ctx context.Context, req ports.PromptRequest) (ports.TurnID, error) {
	crid := str(req.ClientRequestID)
	if req.ClientRequestID == nil {
		crid = db.NewULID()
	}
	var (
		out ports.PromptOut
		err error
	)
	if req.ExpectedRunID != nil {
		out, err = t.w.Orchestrator.PromptExpectRun(ctx, req.BotID, req.Text, crid, *req.ExpectedRunID)
	} else {
		out, err = t.w.Orchestrator.Prompt(ctx, req.BotID, req.Text, crid)
	}
	return out.TurnID, turnError(req.BotID, err)
}

func (t turnControl) CompactBot(ctx context.Context, bot ports.BotID, expected *ports.RunID) error {
	_, err := t.w.Slash.Compact(ctx, bot, expected)
	return turnError(bot, err)
}

func (t turnControl) Interrupt(ctx context.Context, bot ports.BotID, _ string) error {
	s := t.w.ext().Stop
	if s == nil {
		return turnError(bot, unwired("stop service"))
	}
	return turnError(bot, s.InterruptTurn(ctx, bot, nil))
}

func (t turnControl) QueueNotice(ctx context.Context, notice ports.NoticeRequest) error {
	crid := str(notice.DedupeKey)
	if notice.DedupeKey == nil {
		crid = db.NewULID()
	}
	from := "daemon"
	_, err := t.w.Orchestrator.PromptFromAPIQueueIfBusy(ctx, notice.BotID, notice.Text, crid, nil, prompt.DaemonNoticeRelay(&from), false, nil)
	return turnError(notice.BotID, err)
}

type turnClose struct{ w *Wiring }

func (turnClose) PortMode() ports.Mode { return ports.ModeReplay }

func (t turnClose) TurnCloseFence(ctx context.Context, bot ports.BotID) (*ports.HostFence, error) {
	hosts := t.w.env.RT.HostRuntime
	if hosts == nil {
		return nil, nil
	}
	host, err := t.w.botHost(ctx, bot)
	if err != nil {
		return nil, nil
	}
	fence, err := hosts.CurrentFence(ctx, host)
	if err != nil {
		return nil, nil
	}
	return fence, nil
}

func (t turnClose) TurnCloseAuthFailure(ctx context.Context, bot ports.BotID, fence *ports.HostFence) error {
	hook := t.w.ext().TurnClose.AuthFailure
	if hook == nil {
		return unwired("login prompt")
	}
	return hook(ctx, bot, fence)
}

func (t turnClose) TurnCloseOK(ctx context.Context, bot ports.BotID, fence *ports.HostFence) error {
	hook := t.w.ext().TurnClose.TurnOK
	if hook == nil {
		return unwired("login prompt")
	}
	return hook(ctx, bot, fence)
}

func (t turnClose) TurnCloseClearLimit(ctx context.Context, bot ports.BotID) error {
	hook := t.w.ext().TurnClose.ClearLimit
	if hook == nil {
		return unwired("quota limit clear")
	}
	return hook(ctx, bot)
}

type statusEmitter struct{ w *Wiring }

func (s statusEmitter) EmitBotStatus(ctx context.Context, bot ports.BotID) { s.w.botStatus(ctx, bot) }

type systemMessages struct{ w *Wiring }

func (systemMessages) PortMode() ports.Mode { return ports.ModeReplay }

func (s systemMessages) AppendSystemMessage(ctx context.Context, bot ports.BotID, content string) error {
	port := s.w.env.RT.SystemMessages
	if port == nil {
		return unwired("system message writer")
	}
	return port.AppendSystemMessage(ctx, bot, content)
}

func (s systemMessages) AppendSystemMessageIdempotent(ctx context.Context, bot ports.BotID, content string, key *string) error {
	port := s.w.env.RT.SystemMessages
	if port == nil {
		return unwired("system message writer")
	}
	return port.AppendSystemMessageIdempotent(ctx, bot, content, key)
}

type eventSink struct{ w *Wiring }

func (eventSink) PortMode() ports.Mode { return ports.ModeReplay }

func (e eventSink) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	sink := e.w.env.RT.EventSink
	if sink == nil {
		return 0, unwired("event sink")
	}
	return sink.Emit(ctx, event)
}

func (e eventSink) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	return messageBridge(e).BotStatusChanged(ctx, bot)
}

func (e eventSink) CurrentSeq() ports.EventSeq {
	sink := e.w.env.RT.EventSink
	if sink == nil {
		return 0
	}
	return sink.CurrentSeq()
}
