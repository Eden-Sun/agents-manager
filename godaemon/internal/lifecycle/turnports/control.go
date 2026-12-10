package turnports

import (
	"context"
	"errors"
	"reflect"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

var ErrMissingDeps = errors.New("turnports: missing deps")

type Starter interface {
	StartBot(ctx context.Context, bot ports.BotID) (ports.RunID, error)
}

type Stopper interface {
	StopBot(ctx context.Context, bot ports.BotID) (bool, error)
}

type Interrupter interface {
	InterruptTurn(ctx context.Context, bot ports.BotID, expect *ports.TurnID) error
}

type Prompter interface {
	Prompt(ctx context.Context, bot, text, crid string) (ports.PromptOut, error)
	PromptExpectRun(ctx context.Context, bot, text, crid, expectedRun string) (ports.PromptOut, error)
	PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error)
}

type Compactor interface {
	Compact(ctx context.Context, bot string, expectedRunID *string) (prompt.LoginOut, error)
}

type ControlDeps struct {
	Mode       ports.Mode
	Start      Starter
	Stop       Stopper
	Interrupts Interrupter
	Prompts    Prompter
	Slash      Compactor
}

type Control struct{ d ControlDeps }

func NewControl(d ControlDeps) (*Control, error) {
	if d.Mode == "" || anyNil(d.Start, d.Stop, d.Interrupts, d.Prompts, d.Slash) {
		return nil, ErrMissingDeps
	}
	return &Control{d: d}, nil
}

func anyNil(parts ...any) bool {
	for _, p := range parts {
		if p == nil {
			return true
		}
		v := reflect.ValueOf(p)
		k := v.Kind()
		if (k == reflect.Ptr || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice) && v.IsNil() {
			return true
		}
	}
	return false
}

func (c *Control) PortMode() ports.Mode { return c.d.Mode }

func (c *Control) StartBot(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	run, err := c.d.Start.StartBot(ctx, bot)
	if err != nil {
		return "", MapError(bot, err)
	}
	return run, nil
}

func (c *Control) StopBot(ctx context.Context, bot ports.BotID, _ *string) error {
	if _, err := c.d.Stop.StopBot(ctx, bot); err != nil {
		return MapError(bot, err)
	}
	return nil
}

func requestID(crid *string) string {
	if crid != nil {
		return *crid
	}
	return db.NewULID()
}

func (c *Control) SendPrompt(ctx context.Context, req ports.PromptRequest) (ports.TurnID, error) {
	bot, crid := string(req.BotID), requestID(req.ClientRequestID)
	var out ports.PromptOut
	var err error
	if req.ExpectedRunID != nil {
		out, err = c.d.Prompts.PromptExpectRun(ctx, bot, req.Text, crid, string(*req.ExpectedRunID))
	} else {
		out, err = c.d.Prompts.Prompt(ctx, bot, req.Text, crid)
	}
	if err != nil {
		return "", MapError(req.BotID, err)
	}
	return out.TurnID, nil
}

func expected(run *ports.RunID) *string {
	if run == nil {
		return nil
	}
	s := string(*run)
	return &s
}

func (c *Control) CompactBot(ctx context.Context, bot ports.BotID, expectedRunID *ports.RunID) error {
	if _, err := c.d.Slash.Compact(ctx, string(bot), expected(expectedRunID)); err != nil {
		return MapError(bot, err)
	}
	return nil
}

func (c *Control) Interrupt(ctx context.Context, bot ports.BotID, _ string) error {
	if err := c.d.Interrupts.InterruptTurn(ctx, bot, nil); err != nil {
		return MapError(bot, err)
	}
	return nil
}

func (c *Control) QueueNotice(ctx context.Context, n ports.NoticeRequest) error {
	from := "daemon"
	if _, err := c.d.Prompts.PromptFromAPIQueueIfBusy(ctx, string(n.BotID), n.Text, requestID(n.DedupeKey), nil, prompt.DaemonNoticeRelay(&from), false, nil); err != nil {
		return MapError(n.BotID, err)
	}
	return nil
}

func valueText(e *ports.LcError) string {
	if e.Body != nil {
		if s, err := serdejson.MarshalSortedString(e.Body); err == nil {
			return s
		}
	}
	return e.Error()
}

func MapError(bot ports.BotID, err error) error {
	var te *ports.TurnError
	if errors.As(err, &te) {
		return err
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return ports.NewTurnErrorCause(ports.TurnFailed, bot, err.Error(), err)
	}
	kind, msg := ports.TurnFailed, valueText(lc)
	switch lc.Kind {
	case ports.LcNotFound:
		if lc.Message == "bot" {
			kind, msg = ports.TurnBotNotFound, ""
		} else {
			msg = "not found: " + lc.Message
		}
	case ports.LcNotFoundValue:
	case ports.LcConflict:
		kind = ports.TurnBusy
	case ports.LcUpstream:
		kind, msg = ports.TurnUnavailable, lc.Message
	case ports.LcBad:
		kind, msg = ports.TurnInvalidRequest, lc.Message
	case ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden:
		kind = ports.TurnInvalidRequest
	case ports.LcUnavailable, ports.LcUncommitted:
		kind = ports.TurnUnavailable
	}
	return ports.NewTurnErrorCause(kind, bot, msg, err)
}
