package webpush

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	IncidentLoopName   = "webpush-incident"
	MainLoopName       = "webpush-main"
	ExtraLoopName      = "webpush-extra"
	ResetCreditEvery   = 60 * time.Second
	ResetCreditFirst   = 30 * time.Second
	NewModelsScanEvery = 6 * time.Hour
	NewModelsScanFirst = 120 * time.Second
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
		go fn(ctx)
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

type ExtraLoop struct {
	Svc         *Service
	Snapshot    ResetCreditSnapshot
	NewModels   NewModelsScan
	BuildSHA    string
	SetObserver func(supervisorinbox.InboxObserver)
}

func NewExtraLoop(svc *Service, snap ResetCreditSnapshot, newModels NewModelsScan, buildSHA string, setObserver func(supervisorinbox.InboxObserver)) *ExtraLoop {
	return &ExtraLoop{Svc: svc, Snapshot: snap, NewModels: newModels, BuildSHA: buildSHA, SetObserver: setObserver}
}

func (l *ExtraLoop) periodic(ctx context.Context, every, first time.Duration, tick func(context.Context)) {
	delay := first
	for {
		if err := l.Svc.d.Clock.Sleep(ctx, delay); err != nil {
			return
		}
		tick(ctx)
		delay = every
	}
}

func (l *ExtraLoop) Run(ctx context.Context) {
	if l.SetObserver != nil {
		l.SetObserver(func(_, kind string, payload map[string]any) {
			l.Svc.SpawnSystemAlert(context.WithoutCancel(ctx), kind, payload)
		})
	}
	_ = BuildChanged(ctx, l.Svc.d.FS, l.Svc.d.DataDir, l.BuildSHA)
	var wg sync.WaitGroup
	if l.NewModels != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.periodic(ctx, NewModelsScanEvery, NewModelsScanFirst, l.NewModels.Run)
		}()
	}
	if l.Snapshot != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.periodic(ctx, ResetCreditEvery, ResetCreditFirst, func(c context.Context) {
				l.Svc.ScanResetCredits(c, l.Snapshot.SnapshotWithHeldBots(c), l.Svc.d.Clock.Now())
			})
		}()
	}
	wg.Wait()
}
