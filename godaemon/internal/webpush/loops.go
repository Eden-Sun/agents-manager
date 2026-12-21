package webpush

import (
	"context"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	ClaudeAliasLoopName = "webpush-claude-aliases"
	IncidentLoopName    = "webpush-incident"
	MainLoopName        = "webpush-main"
	NewModelsLoopName   = "webpush-new-models"
	ResetCreditLoopName = "webpush-reset-credits"
	ResetCreditEvery    = 60 * time.Second
	ResetCreditFirst    = 30 * time.Second
	NewModelsScanEvery  = 6 * time.Hour
	NewModelsScanFirst  = 120 * time.Second
	ClaudeAliasEvery    = 5 * time.Minute
	ClaudeAliasFirst    = 3 * time.Minute
)

func toEvent(ev eventbus.WsEvent) WsEvent {
	data, _ := serdejson.DecodeAny(string(ev.Data()))
	m, _ := data.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return WsEvent{Seq: uint64(ev.Seq), Kind: ev.Kind, Data: m}
}

func consume(ctx context.Context, rx *eventbus.Receiver[eventbus.WsEvent], handle func(WsEvent)) {
	for {
		ev, err := rx.Recv(ctx)
		var lagged *eventbus.LaggedError
		switch {
		case errors.As(err, &lagged):
			continue
		case err != nil:
			if ctx.Err() != nil {
				rx.Close()
			}
			return
		}
		handle(toEvent(ev))
	}
}

type MainLoop struct {
	Svc      *Service
	Notifier *MainNotifier
	rx       *eventbus.Receiver[eventbus.WsEvent]
}

func NewMainLoop(svc *Service, bus *eventbus.Bus) *MainLoop {
	return &MainLoop{Svc: svc, Notifier: NewMainNotifier(svc.d.Clock), rx: bus.Subscribe()}
}

func (l *MainLoop) Run(ctx context.Context) {
	consume(ctx, l.rx, func(ev WsEvent) {
		if ev.Kind != "turn_updated" {
			l.Svc.HandleEvent(ctx, l.Notifier, ev)
			return
		}
		fn := func(c context.Context) { l.Svc.HandleEvent(c, l.Notifier, ev) }
		if l.Svc.d.Tasks != nil {
			l.Svc.d.Tasks.Go(ctx, "webpush-turn", fn)
			return
		}
		go func() {
			defer gosafe.Recover("webpush.MainLoop.Run")
			fn(ctx)
		}()
	})
}

type IncidentLoop struct {
	Svc      *Service
	Notifier *IncidentNotifier
	rx       *eventbus.Receiver[eventbus.WsEvent]
}

func NewIncidentLoop(svc *Service, bus *eventbus.Bus) *IncidentLoop {
	return &IncidentLoop{Svc: svc, Notifier: NewIncidentNotifier(svc.d.Clock), rx: bus.Subscribe()}
}

func (l *IncidentLoop) Run(ctx context.Context) {
	consume(ctx, l.rx, func(ev WsEvent) { l.Svc.HandleIncidentEvent(ctx, l.Notifier, ev) })
}

type ResetCreditSnapshot interface {
	SnapshotWithHeldBots(ctx context.Context) map[string]any
}

type NewModelsScan interface {
	Run(ctx context.Context)
}

func WireExtraNotifiers(ctx context.Context, svc *Service, buildSHA string, setObserver func(supervisorinbox.InboxObserver)) {
	if setObserver != nil {
		setObserver(func(_, kind string, payload map[string]any) {
			svc.SpawnSystemAlert(context.WithoutCancel(ctx), kind, payload)
		})
	}
	_ = BuildChanged(ctx, svc.d.FS, svc.d.DataDir, buildSHA)
}

func periodic(ctx context.Context, svc *Service, every, first time.Duration, tick func(context.Context)) {
	delay := first
	for {
		if err := svc.d.Clock.Sleep(ctx, delay); err != nil {
			return
		}
		tick(ctx)
		delay = every
	}
}

type NewModelsLoop struct {
	Svc  *Service
	Scan NewModelsScan
}

func (l *NewModelsLoop) Run(ctx context.Context) {
	periodic(ctx, l.Svc, NewModelsScanEvery, NewModelsScanFirst, l.Scan.Run)
}

type ClaudeAliasLoop struct {
	Svc  *Service
	Scan NewModelsScan
}

func (l *ClaudeAliasLoop) Run(ctx context.Context) {
	periodic(ctx, l.Svc, ClaudeAliasEvery, ClaudeAliasFirst, l.Scan.Run)
}

type ResetCreditLoop struct {
	Svc      *Service
	Snapshot ResetCreditSnapshot
}

func (l *ResetCreditLoop) Run(ctx context.Context) {
	periodic(ctx, l.Svc, ResetCreditEvery, ResetCreditFirst, func(c context.Context) {
		l.Svc.ScanResetCredits(c, l.Snapshot.SnapshotWithHeldBots(c), l.Svc.d.Clock.Now())
	})
}
