package runwire

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexmigration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexquestion"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	LoopBotTrashGC = "bot-trash-gc"
	LoopAgyImages  = "agy-images-collect"
	LoopAttach     = "attach-sweep"
	LoopSurvey     = "survey-watcher"

	StepPurgeDeleted = 140
	StepHealCLIHooks = 160
	TrashGCEvery     = 24 * time.Hour
)

type Options struct {
	ReadDB           *sql.DB
	Isolated         bool
	DaemonPATH       *string
	Identities       func(ctx context.Context, host string) []tools.Identity
	InstallLocalShim func(ctx context.Context, botDir string, names []string) (string, error)
	RoleOverlayEnv   func(ctx context.Context, bot db.Bot) (map[string]string, error)
	InterruptHook    func(ctx context.Context, host string) bool
}

type Loop struct {
	Name        string
	Restartable bool
	Run         func(context.Context)
}

type Step struct {
	Order int
	Name  string
	Run   func(context.Context) error
}

type Run struct {
	Base *Base

	Watches          *messages.PaneWatches
	Stop             *stop.Service
	Purger           *stop.Purger
	Start            *start.Service
	Setup            setup.Deps
	AlertState       *lcaux.AlertState
	Alerts           lcaux.AlertDeps
	Services         lcaux.ServicesDeps
	DefaultSession   lcaux.DefaultSessionDeps
	DefaultConnected *DefaultConnected
	Overlay          RunOverlay
	Inbox            InboxPusher
	Blocked          *blockedreason.Tracker
	CodexQuestions   codexquestion.Observer
	CodexMigration   *codexmigration.Tracker
}

func Build(b *Base, opts Options) (*Run, error) {
	if b != nil && b.Counts == nil && b.RT != nil && b.RT.Clock != nil {
		b.Counts = lcaux.NewBackgroundCounts(b.RT.Clock)
	}
	if err := b.Validate(); err != nil {
		return nil, err
	}
	if opts.ReadDB == nil {
		return nil, errors.New("runwire：Options.ReadDB 必填（setup 讀專案與籠子）")
	}
	r := &Run{
		Base:             b,
		Watches:          messages.NewPaneWatches(),
		AlertState:       lcaux.NewAlertState(),
		DefaultConnected: &DefaultConnected{},
		Overlay:          RunOverlay{B: b},
		Inbox:            InboxPusher{B: b},
		Blocked:          b.BlockedReasons(),
	}
	r.CodexQuestions = b.CodexQuestions(r.Blocked)
	r.CodexMigration = r.codexMigration()
	r.Blocked.Sources.CodexMigrationDialog = r.CodexMigration.OpenDialog
	if b.Peers.BlockedReason == nil {
		b.Peers.BlockedReason = r.Blocked.JSON
	}
	var err error
	if r.Stop, err = stop.New(stop.Deps{
		Store:       b.Store,
		Locks:       b.RT.BotLock,
		Herdr:       b.RT.HerdrPort,
		Hosts:       StopHosts{LateHostRuntime{B: b}},
		Clock:       b.RT.Clock,
		Tasks:       b.RT.BgTasks,
		FS:          b.RT.LocalFS,
		Transcripts: LateTranscripts{B: b},
		Events:      StartEvents{B: b},
		Status:      statusEmitter{b},
		Watches:     r.Watches,
		Queue:       LateQueue{B: b},
		Runtime:     StopRuntime{B: b},
		Turns:       StopTurns{B: b},
		API:         LateAPIBots{B: b},
	}); err != nil {
		return nil, err
	}
	b.Peers.Stop = func() *stop.Service { return r.Stop }
	r.Purger = &stop.Purger{
		Store:    b.Store,
		FS:       b.RT.LocalFS,
		Trash:    StopTrash{B: b},
		DataDir:  b.DataDir,
		Remote:   StopRemoteHosts{B: b},
		Exec:     b.RT.HostExec,
		Clock:    b.RT.Clock,
		Instance: b.Instance,
	}

	if r.Start, err = start.New(start.Deps{
		Store:       b.Store,
		Locks:       b.RT.BotLock,
		Clock:       b.RT.Clock,
		Tasks:       b.RT.BgTasks,
		Events:      StartEvents{B: b},
		Status:      statusEmitter{b},
		Queue:       LateQueue{B: b},
		Settle:      r.Stop.Settler(),
		Messages:    LateMessages{B: b},
		Forks:       StartForkSources{B: b},
		Naming:      StartNamingPolicy{B: b},
		Hosts:       StartHosts{B: b},
		Routes:      StartRoutes{B: b},
		Identities:  StartIdentities{B: b},
		Preflight:   StartPreflight{B: b},
		Launcher:    StartLauncher{B: b},
		Flags:       StartFlags{B: b},
		Transcripts: StartTranscripts{B: b},
		Nudges:      StartNudges{B: b},
		Effects:     StartEffects{B: b},
		API:         StartAPIBots{B: b},
		Jobs:        StartBackgroundJobs{B: b},
		Intents:     StartIntents{B: b},
		Holds:       StartHolds{B: b},
		Stopper:     r.Stop,
		Exits:       StartExits{B: b},
		Child:       StartChildOps{B: b},
		ChildSafety: StartChildSafety{B: b},
		Prompts:     StartPrompts{B: b},
		Sends:       StartSends{B: b},
	}); err != nil {
		return nil, err
	}

	r.Alerts = b.AlertDeps(r.AlertState)
	r.Services = b.ServicesDeps()
	r.DefaultSession = b.DefaultSessionDeps(opts.Isolated, r.DefaultConnected)
	r.Setup = setup.Deps{
		FS:               b.RT.LocalFS,
		Exec:             b.RT.HostExec,
		Hosts:            SetupHosts{B: b},
		Config:           LateConfig{B: b},
		DB:               opts.ReadDB,
		Clock:            b.RT.Clock,
		Events:           LateEvents{B: b},
		Meta:             b.RT.RuntimeMeta,
		Instance:         b.Instance,
		DaemonPATH:       opts.DaemonPATH,
		Identities:       orIdentities(opts.Identities),
		InstallLocalShim: orShim(opts.InstallLocalShim),
		RoleOverlayEnv:   orOverlay(opts.RoleOverlayEnv),
		InterruptHook:    orInterrupt(opts.InterruptHook),
		Codex:            SetupCodexHooks{B: b},
		Hooks:            SetupCLIHooks{B: b},
		Guard:            SetupRemoteGuard{B: b},
		Share:            SetupShare{B: b},
		Inbox:            SetupInbox{B: b},
	}
	return r, nil
}

func orIdentities(f func(context.Context, string) []tools.Identity) func(context.Context, string) []tools.Identity {
	if f != nil {
		return f
	}
	return func(context.Context, string) []tools.Identity { return nil }
}

func orShim(f func(context.Context, string, []string) (string, error)) func(context.Context, string, []string) (string, error) {
	if f != nil {
		return f
	}
	return func(context.Context, string, []string) (string, error) { return "", ErrNotPorted }
}

func orOverlay(f func(context.Context, db.Bot) (map[string]string, error)) func(context.Context, db.Bot) (map[string]string, error) {
	if f != nil {
		return f
	}
	return func(context.Context, db.Bot) (map[string]string, error) { return nil, ErrNotPorted }
}

func orInterrupt(f func(context.Context, string) bool) func(context.Context, string) bool {
	if f != nil {
		return f
	}
	return func(context.Context, string) bool { return false }
}

func (r *Run) Loops() []Loop {
	b := r.Base
	peerLoop := func(name string, get func(*Peers) func(context.Context)) Loop {
		return Loop{Name: name, Run: func(ctx context.Context) {
			if f := get(b.Peers); f != nil {
				f(ctx)
			}
		}}
	}
	return []Loop{
		{Name: LoopBotTrashGC, Run: r.trashLoop},
		peerLoop(LoopAgyImages, func(p *Peers) func(context.Context) { return p.AgyImagesLoop }),
		{Name: LoopAttach, Run: r.attachLoop},
		peerLoop(LoopSurvey, func(p *Peers) func(context.Context) { return p.SurveyLoop }),
	}
}

func (r *Run) trashLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.Base.RT.Clock.After(TrashGCEvery):
		}
		r.Purger.Trash.GC(ctx)
	}
}

func (r *Run) Recover() []Step {
	return []Step{
		{Order: StepPurgeDeleted, Name: "purge_deleted_bot_dirs", Run: func(ctx context.Context) error {
			r.Purger.PurgeDeletedBotDirs(ctx)
			return nil
		}},
		{Order: StepHealCLIHooks, Name: "grok_agy_hook_heal", Run: r.Base.HealCLIHooks},
		{Order: StepReconcileAttachments, Name: "attach_reconcile_orphans", Run: r.Base.ReconcileAttachments},
	}
}

func (r *Run) OnChildBlocked(ctx context.Context, run db.Run) {
	done := r.AlertState.StartWorking(run.BotID)
	r.Base.RT.BgTasks.Go(ctx, "child alert", func(ctx context.Context) {
		defer done()
		if err := r.Base.RT.Clock.Sleep(ctx, lcaux.AlertSettle); err != nil {
			return
		}
		lcaux.KeepTelling(ctx, r.Alerts, run, lcaux.AlertRetry[:])
	})
}

func (r *Run) MarkRunExited(ctx context.Context, runID, reason string) bool {
	return !r.Base.markRunExited(ctx, runID, reason)
}

func (r *Run) SyncDefault(ctx context.Context) error {
	return lcaux.SyncDefaultSession(ctx, r.DefaultSession)
}

func (r *Run) SetDefaultConnected(ctx context.Context, up bool) {
	r.DefaultSession.Host.SetDefaultConnected(ctx, up)
}
