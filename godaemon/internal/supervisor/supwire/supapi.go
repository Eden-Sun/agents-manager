package supwire

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrolsetup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func lcNotPorted(name string) error {
	return &ports.LcError{Kind: ports.LcUnavailable, Message: notPorted(name).Error()}
}

type Reads struct{ Store *db.CoreStore }

var _ supapi.Reads = Reads{}

func (r Reads) Reviews(ctx context.Context, assignmentID string) ([]map[string]any, error) {
	return store.Reviews(ctx, r.Store, assignmentID)
}

func (r Reads) AmendReviewEvidence(ctx context.Context, reviewID string, expected, evidence *string) (bool, error) {
	return store.AmendReviewEvidence(ctx, r.Store, reviewID, expected, evidence)
}

func (r Reads) Inbox(ctx context.Context, limit int64) ([]store.InboxRow, error) {
	return store.Inbox(ctx, r.Store, limit)
}

func (r Reads) OpenInboxCount(ctx context.Context) (int64, error) {
	return store.OpenInboxCount(ctx, r.Store)
}

func (r Reads) PendingCount(ctx context.Context) (int64, error) {
	return store.PendingCount(ctx, r.Store)
}

type MaintAPI struct{ Deps maint.Deps }

var _ supapi.Maintenance = MaintAPI{}

func (m MaintAPI) SafetyAs(ctx context.Context, exclude []string, approval, owner *string) (map[string]any, error) {
	return m.Deps.Safety(ctx, exclude, approval, owner)
}

func (m MaintAPI) AcquireWithRequest(ctx context.Context, in supapi.AcquireRequest) (map[string]any, error) {
	return m.Deps.Acquire(ctx, maint.AcquireRequest{
		Resource: in.Resource, Owner: in.Owner, ApprovalID: in.ApprovalID, Commit: in.Commit,
		TTLSecs: in.TTLSecs, RequireIdle: in.RequireIdle, Exclude: in.ExcludeBotIDs, RequestID: in.RequestID,
	})
}

func (m MaintAPI) Release(ctx context.Context, resource, owner string, fence int64, proof store.LeaseProof) (bool, error) {
	return maint.Release(ctx, m.Deps, resource, owner, fence, proof)
}

func (MaintAPI) LeaseDeadline(ttlDeadline string, approvalExpiry *string) string {
	return maint.LeaseDeadline(ttlDeadline, approvalExpiry)
}

type LoopCtl struct {
	C  *controller.Controller
	RT *controller.Runtime
}

var _ supapi.LoopController = LoopCtl{}

func (l LoopCtl) Reconcile(ctx context.Context) { l.C.Reconcile(ctx) }

func (l LoopCtl) Tick(ctx context.Context) { l.RT.TickOnce(ctx) }

func (l LoopCtl) OnTurnDone(ctx context.Context, turnID, status string) {
	l.C.OnTurnDone(ctx, turnID, status)
}

func (l LoopCtl) LateReplyForTurn(ctx context.Context, turnID, status string) {
	l.C.LateReplyForTurn(ctx, turnID, status)
}

type APICtl struct{ C *controller.Controller }

var _ supapi.Controller = APICtl{}

func (a APICtl) Reconcile(ctx context.Context) { a.C.Reconcile(ctx) }

func (a APICtl) Dispatch(ctx context.Context, assignmentID string) { a.C.Dispatch(ctx, assignmentID) }

func (APICtl) StartRequested(context.Context) error {
	return lcNotPorted("supervisor::start_requested")
}

func (APICtl) StopRequested(context.Context) error { return lcNotPorted("supervisor::stop_requested") }

func (APICtl) Assign(context.Context, supapi.AssignRequest) (map[string]any, error) {
	return nil, lcNotPorted("supervisor::assign")
}

func (APICtl) CheckAssignable(context.Context, string) error {
	return lcNotPorted("supervisor::check_assignable")
}

type Status struct{}

var _ supapi.Status = Status{}

func (Status) StatusJSON(context.Context) (map[string]any, error) {
	return nil, lcNotPorted("supervisor::status_json")
}

func (Status) SanitizedState(context.Context) (map[string]any, error) {
	return nil, lcNotPorted("supervisor::sanitized_state")
}

func (Status) HealthSnapshot(context.Context) (map[string]any, error) {
	return nil, lcNotPorted("supervisor::health::snapshot (needs status_json)")
}

func (Status) KillGuardHealth() any { return nil }

type Setup struct {
	FS         ports.LocalFS
	DataDir    string
	PersonaDoc string
	Patrol     patrolsetup.Deps
}

var _ supapi.Setup = Setup{}

const managerBotName = "AGM"

func (s Setup) EnsureEnv(ctx context.Context) (string, string, any, error) {
	out, err := patrolsetup.EnsureEnv(ctx, s.Patrol)
	if err != nil {
		return "", "", nil, setupErr(err)
	}
	return out.ProjectID, out.BotID, deployedJSON(out.Deployed), nil
}

func (s Setup) EffectivePersona(ctx context.Context) (string, error) {
	text, _, err := patrolsetup.EffectivePersona(ctx, s.Patrol.Store, s.PersonaDoc)
	return text, setupErr(err)
}

func (s Setup) PersonaBody() string { return responder.PersonaBody(s.PersonaDoc) }

func (s Setup) AgmDir() string { return filepath.Join(s.DataDir, "supervisor", managerBotName) }

func (s Setup) WriteFile(path string, data []byte) error {
	if s.FS == nil {
		return unwired("local fs")
	}
	return s.FS.WriteFileAtomic(context.Background(), path, data, 0o644)
}

func (s Setup) ProjectPersona(ctx context.Context, botID, text string) error {
	err := patrolsetup.ProjectPersona(ctx, s.Patrol, botID, text)
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return projection.CfgErr(err)
	}
	return setupErr(err)
}

type Candidate struct {
	Switch *supapi.Switch
	mode   ports.Mode
}

func NewCandidate(sw *supapi.Switch, mode ports.Mode) Candidate {
	return Candidate{Switch: sw, mode: mode}
}

var (
	_ controller.CandidateSwitch = Candidate{}
	_ ports.CandidateSwitch      = Candidate{}
)

func (c Candidate) PortMode() ports.Mode { return c.mode }

func (c Candidate) SwitchSupervisorCandidate(ctx context.Context, next, reason string, resetAt *string) (bool, error) {
	if c.Switch == nil {
		return false, lcUnwired("supervisor candidate switch")
	}
	return c.Switch.SwitchCandidate(ctx, next, reason, resetAt)
}

type SwitchPorts struct {
	src Sources
	C   func() *controller.Controller
}

var _ supapi.SwitchPorts = SwitchPorts{}

func (p SwitchPorts) QuotaResetAt(ctx context.Context, identity string) *string {
	if p.C == nil {
		return nil
	}
	c := p.C()
	if c == nil {
		return nil
	}
	return c.QuotaResetAt(ctx, identity)
}

func (p SwitchPorts) RecordModel(ctx context.Context, botID, model, effort string) error {
	if p.src.RecordModel == nil {
		return unwired("config projection (record the supervisor model)")
	}
	return p.src.RecordModel(ctx, botID, model, effort)
}

func (p SwitchPorts) ApplyLiveSetting(ctx context.Context, botID string, keys []string) bool {
	if p.src.ApplyLive == nil {
		return false
	}
	return p.src.ApplyLive(ctx, botID, keys)
}

func (p SwitchPorts) StopBot(ctx context.Context, botID string) error {
	s, err := p.src.stopper()
	if err != nil {
		return err
	}
	_, err = s.StopBot(ctx, botID)
	return err
}

func (p SwitchPorts) StartManager(ctx context.Context, note string) error {
	if p.src.StartManager == nil {
		return lcNotPorted("supervisor::start_manager")
	}
	return p.src.StartManager(ctx, note)
}

type OpLocker struct {
	L      *controller.OpLock
	mu     sync.Mutex
	unlock func()
}

var _ sync.Locker = (*OpLocker)(nil)

func (o *OpLocker) Lock() {
	unlock, _ := o.L.Lock(context.Background())
	o.mu.Lock()
	o.unlock = unlock
	o.mu.Unlock()
}

func (o *OpLocker) Unlock() {
	o.mu.Lock()
	unlock := o.unlock
	o.unlock = nil
	o.mu.Unlock()
	if unlock != nil {
		unlock()
	}
}

type ControllerRuntime struct {
	Loop *supapi.Loop
	mode ports.Mode
}

func NewControllerRuntime(loop *supapi.Loop, mode ports.Mode) ControllerRuntime {
	return ControllerRuntime{Loop: loop, mode: mode}
}

var _ ports.ControllerRuntime = ControllerRuntime{}

func (c ControllerRuntime) PortMode() ports.Mode { return c.mode }

func (c ControllerRuntime) SpawnSupervisorController(_ context.Context, generation int64) error {
	if c.Loop == nil {
		return unwired("supervisor controller loop")
	}
	c.Loop.Spawn(generation)
	return nil
}
