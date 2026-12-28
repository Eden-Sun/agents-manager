package supwire

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrol"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/rolefaults"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	RuntimeLoopName = "supervisor-runtime"

	StepCLIRefresh     = "supervisor cli refresh"
	StepReleaseRestart = "maintenance release restart lease"
	OrderSupervisor    = 190
	OrderMaintenance   = 200
)

var ErrMissingConfig = errors.New("supervisor wiring: missing configuration")

type Config struct {
	Sources

	Locks       ports.BotLock
	FS          ports.LocalFS
	Panes       ports.RunPaneReader
	Herdr       ports.HerdrPort
	HostRuntime ports.HostRuntime
	TurnBus     *eventbus.TurnBus
	Spawner     supapi.Spawner
	Emit        func(kind string, payload map[string]any)

	DataDir     string
	PersonaDoc  string
	EmbeddedCLI string
	Setup       SetupPorts

	Supervisor      func() controller.Config
	Thresholds      func() health.Thresholds
	ResponderNotify func() responder.NotifyConfig
	Hosts           func(ctx context.Context) ([]health.HostLink, error)
	Guards          func(ctx context.Context) ([]health.GuardPending, error)
	GuardReported   func(host string) bool
	Snapshot        func(ctx context.Context) (map[string]any, error)
	CodeCommits     func(ctx context.Context) uint64
}

func (c Config) missing() []string {
	var out []string
	check := func(name string, absent bool) {
		if absent {
			out = append(out, name)
		}
	}
	check("Store", c.Store == nil)
	check("Clock", c.Clock == nil)
	check("Locks", c.Locks == nil)
	check("FS", c.FS == nil)
	check("Panes", c.Panes == nil)
	check("Herdr", c.Herdr == nil)
	check("HostRuntime", c.HostRuntime == nil)
	check("TurnBus", c.TurnBus == nil)
	check("Spawner", c.Spawner == nil)
	check("Emit", c.Emit == nil)
	check("DataDir", c.DataDir == "")
	check("EmbeddedCLI", c.EmbeddedCLI == "")
	check("Supervisor", c.Supervisor == nil)
	check("Thresholds", c.Thresholds == nil)
	return out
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

type Wiring struct {
	cfg Config

	Lock       *controller.OpLock
	Locker     *OpLocker
	Turns      *Turns
	Quota      *Quota
	Judge      *Judge
	Probes     *HostProbes
	Account    *LocalAccount
	Incidents  *IncidentState
	Window     Window
	Faults     *rolefaults.Table
	Segments   *Segments
	Controller *controller.Controller
	Runtime    *controller.Runtime
	Loop       *supapi.Loop
	Switch     *supapi.Switch
	Maint      maint.Deps
	Sleep      idlesleep.Deps
	Health     *HealthLoop
	Timing     *policy.Recorder
	Deploy     *patrol.Deploy
	Patrol     *patrol.Service

	triage             releaseTriageCache
	missingParts       sync.Map
	responderDeadlines *health.DeadlineCache
}

func Build(cfg Config) (*Wiring, error) {
	if m := cfg.missing(); len(m) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrMissingConfig, strings.Join(m, ", "))
	}
	w := &Wiring{responderDeadlines: &health.DeadlineCache{}}
	if cfg.StartManager == nil && cfg.Starter != nil {
		cfg.StartManager = func(ctx context.Context, note string) error { return w.Patrol.StartManager(ctx, &note) }
	}
	w.cfg = cfg
	src := cfg.Sources
	w.Deploy = &patrol.Deploy{FS: cfg.FS, DataDir: cfg.DataDir, Build: patrol.CurrentBuild()}
	w.Deploy.StartedAt()
	w.Lock = controller.NewOpLock()
	w.Locker = &OpLocker{L: w.Lock}
	w.Turns = NewTurns(src)
	w.Quota = NewQuota(src)
	w.Judge = NewJudge(src)
	w.Probes = NewHostProbes(src)
	w.Account = NewLocalAccount(src)
	w.Incidents = NewIncidentState(src.mode())
	w.Window = NewWindow(cfg.Store, src.mode())
	w.Timing = policy.NewRecorder(cfg.Clock.Now)

	var err error
	if w.Faults, err = rolefaults.New(rolefaults.Deps{Store: cfg.Store, Panes: cfg.Panes, Quota: w.Quota}); err != nil {
		return nil, err
	}

	w.Maint = maint.Deps{
		Store: cfg.Store, Probes: w.Probes, Account: w.Account, Emit: maint.Emit(cfg.Emit),
		CodeCommits: cfg.CodeCommits, ActiveCalls: src.ActiveVoiceCalls, Typing: src.Typing, PhoneInUse: src.PhoneInUse,
	}
	w.Sleep = idlesleep.Deps{
		Store: cfg.Store, Locks: cfg.Locks, Turns: w.Turns, Probes: w.Probes, Background: w.Account,
		Panes: idlesleep.HerdrPaneShells{Store: cfg.Store, Herdr: cfg.Herdr, HostRun: cfg.HostRuntime},
		FS:    cfg.FS, Emit: cfg.Emit, RacePoint: func(string, string) {},
	}

	w.Loop = &supapi.Loop{Store: cfg.Store, Spawner: cfg.Spawner, Turns: cfg.TurnBus}
	w.Switch = &supapi.Switch{
		Store: cfg.Store,
		Ports: SwitchPorts{src: src, C: func() *controller.Controller { return w.Controller }},
		Emit:  cfg.Emit,
		Spawn: w.Loop.Spawn,
	}

	w.Controller, err = controller.New(controller.Deps{
		Store: cfg.Store, Turns: w.Turns, Quota: w.Quota, Judge: w.Judge, Maint: w.Window, Faults: w.Faults,
		Switch: NewCandidate(w.Switch, src.mode()), Config: cfg.Supervisor, Emit: controller.Emit(cfg.Emit), Lock: w.Lock, Now: cfg.Clock.Now,
	})
	if err != nil {
		return nil, err
	}

	w.Patrol, err = patrol.New(patrol.Deps{
		Store: cfg.Store, Lock: w.Locker, Turns: w.Turns, Controller: w.Controller, Judge: w.Judge, Emit: cfg.Emit,
		SpawnController: w.Loop.Spawn, Faults: w.Faults.Reason, Deploy: w.Deploy, HostConnected: src.hostConnected, Lamp: src.lamp,
	})
	if err != nil {
		return nil, err
	}

	var watchdog *health.WatchdogRuntime
	if src.StartManager != nil {
		watchdog = &health.WatchdogRuntime{
			Clock: cfg.Clock, Deadlines: &health.DeadlineCache{},
			Liveness: func(ctx context.Context, botID string) (string, error) {
				return store.ManagerLiveness(ctx, cfg.Store, botID)
			},
			StartManager: src.StartManager,
			Emit:         cfg.Emit,
			Push: func(ctx context.Context, eventKey, kind string, payload map[string]any) (bool, error) {
				_, inserted, err := supervisorinbox.PushInbox(ctx, cfg.Store, eventKey, kind, nil, nil, nil, payload)
				return inserted, err
			},
			Lock: w.Locker,
		}
	}
	w.Segments = &Segments{
		Store: cfg.Store, Faults: w.Faults, Dog: watchdog, Responder: w.ResponderDeps, Sleep: w.Sleep, Emit: maint.Emit(cfg.Emit),
		Spawn: func(f func()) {
			cfg.Spawner.Go(context.Background(), "idle sleep sweep", func(context.Context) { f() })
		},
	}
	w.Runtime, err = controller.NewRuntime(w.Controller, controller.RuntimeDeps{Feed: Feed{Bus: cfg.TurnBus}, Segments: w.Segments, Timing: w.Timing, StartedAt: w.Deploy.StartedTime})
	if err != nil {
		return nil, err
	}
	w.Loop.Controller = LoopCtl{C: w.Controller, RT: w.Runtime}

	snapshot := cfg.Snapshot
	if snapshot == nil {
		snapshot = w.healthSnapshot
	}
	w.Health = &HealthLoop{
		Store: cfg.Store, Clock: cfg.Clock, Faults: w.Faults, Incidents: w.Incidents, Hosts: cfg.Hosts, Guards: cfg.Guards, Reported: cfg.GuardReported,
		Thresholds: cfg.Thresholds, Snapshot: snapshot, DataDir: cfg.DataDir, Emit: cfg.Emit,
	}
	return w, nil
}

func (w *Wiring) FailureInbox() intents.FailureInbox { return intents.SupervisorInbox{} }

func (w *Wiring) APIRuntime() supapi.Runtime {
	return supapi.Runtime{
		Store:       w.cfg.Store,
		Lock:        w.Locker,
		Emit:        w.cfg.Emit,
		Status:      Status{P: w.Patrol, Health: w.healthSnapshot},
		Reads:       Reads{Store: w.cfg.Store},
		Setup:       Setup{FS: w.cfg.FS, DataDir: w.cfg.DataDir, PersonaDoc: w.cfg.PersonaDoc, Patrol: w.patrolDeps()},
		Responder:   ResponderAPI{w: w},
		CLI:         CLIAPI{w: w},
		Controller:  APICtl{C: w.Controller, P: w.Patrol},
		Maintenance: MaintAPI{Deps: w.Maint},
		Turns:       w.Turns,
		Switcher:    w.Switch,
		Respawn:     w.Loop.Respawn,
	}
}

func (w *Wiring) AssignPorts(rt *ports.RuntimeSet) {
	mode := w.cfg.Sources.mode()
	rt.Maintenance = w.Window
	rt.SupervisorTurnOps = NewPortTurnOps(w.Turns)
	rt.SupervisorQuotaOps = NewPortQuotaOps(w.Quota)
	rt.JudgeOps = w.Judge
	rt.HostProbes = w.Probes
	rt.LocalAccountView = w.Account
	rt.IncidentState = w.Incidents
	rt.BotLamp = NewBotLamp(w.cfg.Sources)
	rt.ControllerRuntime = NewControllerRuntime(w.Loop, mode)
	rt.CandidateSwitch = NewCandidate(w.Switch, mode)
}

func (w *Wiring) Loops() []Loop {
	return []Loop{
		{Name: HealthLoopName, Restartable: true, Run: w.Health.Run},
		{Name: RuntimeLoopName, Run: w.Loop.Respawn},
	}
}

func (w *Wiring) Recover() []Step {
	return []Step{
		{Order: OrderSupervisor, Name: StepCLIRefresh, Run: func(ctx context.Context) error {
			w.Deploy.MarkStarted(ctx)
			return w.refreshCLI(ctx)
		}},
		{Order: OrderMaintenance, Name: StepReleaseRestart, Run: func(ctx context.Context) error {
			maint.ReleaseRestartOnStartup(ctx, w.Maint)
			return nil
		}},
	}
}

func (w *Wiring) refreshCLI(ctx context.Context) error {
	defaults := maint.DefaultDirs{Patrol: Setup{DataDir: w.cfg.DataDir}.AgmDir(), Responder: responder.Dir(w.cfg.DataDir)}
	for _, r := range maint.RefreshWith(ctx, w.cfg.Store, w.cfg.FS, maint.ConfiguredRoleDirs(ctx, w.cfg.Store, defaults), w.cfg.EmbeddedCLI) {
		slog.Info("supervisor CLI refresh", "result", r)
	}
	return nil
}

func (w *Wiring) BackfillQuotaLimits(ctx context.Context, host string) {
	w.Runtime.BackfillQuotaLimitsOnce(ctx, host)
}

type heldGuard struct{ bot ports.BotID }

func (g heldGuard) BotID() ports.BotID { return g.bot }
func (heldGuard) Held() bool           { return true }
func (heldGuard) Unlock()              {}

func (w *Wiring) IdleSleepWakeLocked(ctx context.Context, bot ports.BotID, why string) error {
	_, err := w.Sleep.WakeLocked(ctx, heldGuard{bot: bot}, why)
	return err
}

func (w *Wiring) IdleSleepWake(ctx context.Context, bot ports.BotID, why string) (bool, error) {
	return w.Sleep.Wake(ctx, bot, why)
}

func (w *Wiring) ObserveStatus(runID ports.RunID, status string) {
	idlesleep.ObserveStatus(runID, status)
}

func (w *Wiring) RetainRuns(active []string) { idlesleep.RetainRuns(active) }

func (w *Wiring) WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable) {
	return maint.WindowHeldNow(ctx, w.cfg.Store)
}

func DefaultSupervisorConfig() controller.Config {
	return controller.Config{NotifyIntervalSecs: 600, NotifyAckDeadlineSecs: 1800, NotifyMaxAttempts: 5, AssignmentQueueWaitSecs: 1800}
}

func DefaultThresholds() health.Thresholds {
	return health.NewThresholds(120, 300, 7200, 5, ApprovalStalledAfterSecs)
}

const ApprovalStalledAfterSecs int64 = 1800
