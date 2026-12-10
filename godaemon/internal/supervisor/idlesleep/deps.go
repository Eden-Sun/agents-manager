package idlesleep

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type TurnOps interface {
	StartBotLockedWith(ctx context.Context, guard ports.BotLockGuard, opts ports.StartOpts) (ports.RunID, error)
	StopBotLockedIfIdle(ctx context.Context, guard ports.BotLockGuard) (bool, error)
	InsertMessage(ctx context.Context, conversationID string, turnID *ports.TurnID, role, content, source string, incomplete bool, snapshot *string) (ports.MessageRecord, error)
}

type Probes interface {
	ProcessDump(ctx context.Context, host ports.HostID) (string, error)
}

type BackgroundJobs interface {
	BackgroundJobsKnown(runID ports.RunID) (uint32, bool)
}

type PaneShells interface {
	PaneShell(ctx context.Context, run db.Run, pane string) (ports.HerdrPaneShell, error)
}

var ErrNoHerdrClient = errors.New("找不到這個 run 對應的 herdr client")

type HerdrPaneShells struct {
	Store   *db.CoreStore
	Herdr   ports.HerdrPort
	HostRun ports.HostRuntime
}

func (h HerdrPaneShells) PaneShell(ctx context.Context, run db.Run, pane string) (ports.HerdrPaneShell, error) {
	if h.Herdr == nil || h.HostRun == nil {
		return ports.HerdrPaneShell{}, ErrNoHerdrClient
	}
	var host string
	if err := h.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	}); err != nil {
		return ports.HerdrPaneShell{}, ErrNoHerdrClient
	}
	fence, err := h.HostRun.CurrentFence(ctx, ports.HostID(host))
	if err != nil || fence == nil {
		return ports.HerdrPaneShell{}, ErrNoHerdrClient
	}
	session, err := h.HostRun.SessionForRun(ctx, ports.RunID(run.ID))
	if err != nil || session == nil {
		return ports.HerdrPaneShell{}, ErrNoHerdrClient
	}
	return h.Herdr.PaneShell(ctx, *fence, *session, pane)
}

type Deps struct {
	Store      *db.CoreStore
	Locks      ports.BotLock
	Turns      TurnOps
	Probes     Probes
	Background BackgroundJobs
	Panes      PaneShells
	FS         ports.LocalFS
	Emit       func(event string, payload map[string]any)
	RacePoint  func(point, botID string)
}

func (d Deps) raceHit(point, botID string) {
	if d.RacePoint != nil {
		d.RacePoint(point, botID)
	}
}

func (d Deps) emit(event string, payload map[string]any) {
	if d.Emit != nil {
		d.Emit(event, payload)
	}
}

func (d Deps) pathExists(ctx context.Context) func(string) bool {
	return func(p string) bool {
		if d.FS == nil {
			return false
		}
		_, err := d.FS.Stat(ctx, p)
		return err == nil
	}
}

func (d Deps) backgroundJobsKnown(runID string) (uint32, bool) {
	if d.Background == nil {
		return 0, false
	}
	return d.Background.BackgroundJobsKnown(ports.RunID(runID))
}
