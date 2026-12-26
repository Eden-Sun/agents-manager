package runwire

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const LocalHost = "local"

var ErrNotWired error = ports.NewPortError(ports.PortUnavailable, "runwire：這個相依還沒接線")

type Base struct {
	RT           *ports.RuntimeSet
	Store        *db.CoreStore
	State        *appstate.State
	Auth         Authority
	Holds        *intents.Holds
	Intents      *intents.Store
	DataDir      string
	Instance     string
	Home         string
	GrokHome     string
	FoldersRoot  func() (*string, error)
	LocalSession string
	Counts       *lcaux.BackgroundCounts
	Peers        *Peers
	OwnMode      func(ctx context.Context, bot, session string) string

	gates hostGates
}

func (b *Base) Validate() error {
	switch {
	case b == nil:
		return errors.New("runwire：Base 是 nil")
	case b.RT == nil, b.Store == nil, b.State == nil, b.Auth == nil, b.Holds == nil, b.Intents == nil, b.Counts == nil, b.Peers == nil:
		return errors.New("runwire：Base 每個欄位都必填")
	case b.DataDir == "":
		return errors.New("runwire：DataDir 不可為空")
	}
	return nil
}

func (b *Base) RemoteRoot() string { return hosts.RemoteRootFor(b.Instance, b.Instance != "") }

func (b *Base) emit(ctx context.Context, kind string, bot *ports.BotID, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	raw, err := serdejson.MarshalSorted(payload)
	if err != nil {
		return err
	}
	_, err = LateEvents{B: b}.Emit(context.WithoutCancel(ctx), ports.EventEnvelope{Kind: kind, BotID: bot, PayloadJSON: string(raw)})
	return err
}

func (b *Base) emitWarn(ctx context.Context, kind string, bot *ports.BotID, payload map[string]any) {
	if err := b.emit(ctx, kind, bot, payload); err != nil {
		slog.Warn("event not published", "kind", kind, "error", err)
	}
}

func (b *Base) botStatus(ctx context.Context, bot ports.BotID) error {
	return LateEvents{B: b}.BotStatusChanged(context.WithoutCancel(ctx), bot)
}

func (b *Base) fence(ctx context.Context, host string) (*ports.HostFence, error) {
	return b.Auth.CurrentFence(ctx, host)
}

func (b *Base) SessionForHost(host string) (string, bool) {
	if host == LocalHost {
		session := b.LocalSession
		if session == "" && b.Peers.MainSession != nil {
			session = b.Peers.MainSession()
		}
		return session, session != ""
	}
	entry, ok := b.Auth.Resolve(host)
	if !ok {
		return "", false
	}
	return entry.Cfg.HerdrSession, true
}

func (b *Base) targetEpoch(host string) (int64, bool) {
	if host == LocalHost || host == "" {
		return 0, false
	}
	entry, ok := b.Auth.Resolve(host)
	if !ok {
		return 0, false
	}
	return hosts.TargetEpoch(entry.Cfg), true
}
