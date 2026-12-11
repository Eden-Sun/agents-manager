package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type BaseURLs interface {
	ShareBaseURL(ctx context.Context) (*string, error)
}

type BotLinks interface {
	BotConnected(ctx context.Context, botID string) (bool, error)
}

type SharePrompts interface {
	PromptShare(ctx context.Context, botID, composed, crid, token string) (ports.PromptOut, error)
}

type LiveEnv struct {
	SiteAttachments
	Cfg     BaseURLs
	Links   BotLinks
	Prompts SharePrompts
}

func Lamp(connected bool, run *db.Run) string {
	if !connected {
		return "disconnected"
	}
	if run == nil {
		return "offline"
	}
	switch run.State {
	case "starting":
		return "starting"
	case "stopping":
		return "stopping"
	case "stopped", "exited":
		return "offline"
	}
	switch run.AgentStatus {
	case "idle", "working", "blocked":
		return run.AgentStatus
	}
	return "unknown"
}

func (e LiveEnv) ShareBaseURL(ctx context.Context) *string {
	if e.Cfg == nil {
		return nil
	}
	raw, err := e.Cfg.ShareBaseURL(ctx)
	if err != nil {
		return nil
	}
	b, ok := admin.ShareBase(raw)
	if !ok {
		return nil
	}
	return &b
}

func (e LiveEnv) ShareStatus(ctx context.Context, botID string) (string, error) {
	if e.Links == nil {
		return "", fmt.Errorf("%w: bot links", admin.ErrNotWired)
	}
	if e.Store == nil {
		return "unknown", nil
	}
	var run *db.Run
	if err := e.Store.Read(func(q db.CoreConn) error {
		r, err := db.ActiveRun(ctx, q, botID)
		run = r
		return err
	}); err != nil {
		return "unknown", nil
	}
	connected, err := e.Links.BotConnected(ctx, botID)
	if err != nil {
		return "", err
	}
	return Lamp(connected, run), nil
}

func (e LiveEnv) StorageFull(ctx context.Context, botID string) (bool, error) {
	if e.Store == nil {
		return false, errors.New("share storage is not wired")
	}
	return core.IsFull(ctx, e.Store, e.DataDir, botID)
}

func (e LiveEnv) SendShareMessage(ctx context.Context, botID, composed, crid, token string) SendOutcome {
	if e.Prompts == nil {
		return SendOutcome{Kind: SendNotWired, Detail: "share prompts"}
	}
	out, err := e.Prompts.PromptShare(ctx, botID, composed, crid, token)
	if err == nil {
		return SendOutcome{Kind: SendAccepted, MessageID: out.MessageID, Delivery: out.Delivery}
	}
	if errors.Is(err, admin.ErrNotWired) {
		return SendOutcome{Kind: SendNotWired, Detail: "share prompts"}
	}
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcNotFound {
		return SendOutcome{Kind: SendNotFound}
	}
	if errors.As(err, &lc) && lc.Kind == ports.LcConflict {
		detail := lc.Message
		if b, jerr := json.Marshal(lc.Body); jerr == nil && lc.Body != nil {
			detail = string(b)
		}
		return SendOutcome{Kind: SendConflict, Detail: detail}
	}
	return SendOutcome{Kind: SendFailed, Detail: err.Error()}
}
