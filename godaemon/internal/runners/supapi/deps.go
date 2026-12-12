package supapi

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type Status interface {
	StatusJSON(ctx context.Context) (map[string]any, error)
	SanitizedState(ctx context.Context) (map[string]any, error)
	HealthSnapshot(ctx context.Context) (map[string]any, error)
	KillGuardHealth() any
}

type Reads interface {
	Reviews(ctx context.Context, assignmentID string) ([]map[string]any, error)
	AmendReviewEvidence(ctx context.Context, reviewID string, expected, evidence *string) (bool, error)
	Inbox(ctx context.Context, limit int64) ([]store.InboxRow, error)
	OpenInboxCount(ctx context.Context) (int64, error)
	PendingCount(ctx context.Context) (int64, error)
}

type Setup interface {
	EnsureEnv(ctx context.Context) (projectID, botID string, deployed any, err error)
	EffectivePersona(ctx context.Context) (string, error)
	PersonaBody() string
	AgmDir() string
	WriteFile(path string, data []byte) error
	ProjectPersona(ctx context.Context, botID, text string) error
}

type Controller interface {
	Reconcile(ctx context.Context)
	Dispatch(ctx context.Context, assignmentID string)
	StartRequested(ctx context.Context) error
	StopRequested(ctx context.Context) error
	Assign(ctx context.Context, in AssignRequest) (map[string]any, error)
	CheckAssignable(ctx context.Context, targetBotID string) error
}

type AssignRequest struct {
	TargetBotID     string
	Text            string
	ClientRequestID string
	SourceTurnID    *string
	Ownership       []string
	ExpectsReview   bool
	ReviewRole      *store.Role
	Actor           *store.Role
	Ack             bool
	ReplyTo         *string
}

type AcquireRequest struct {
	Resource      string
	Owner         string
	ApprovalID    string
	Commit        *string
	TTLSecs       int64
	RequireIdle   bool
	ExcludeBotIDs []string
	RequestID     *string
}

type Maintenance interface {
	SafetyAs(ctx context.Context, exclude []string, approval, owner *string) (map[string]any, error)
	AcquireWithRequest(ctx context.Context, in AcquireRequest) (map[string]any, error)
	Release(ctx context.Context, resource, owner string, fence int64, proof store.LeaseProof) (bool, error)
	LeaseDeadline(ttlDeadline string, approvalExpiry *string) string
}

type Turns interface {
	AssignmentWithdrawal(ctx context.Context, turnID string) (*string, error)
	RevokeQueuedTurn(ctx context.Context, turnID, why string) (bool, error)
	ScheduleFlushRetry(botID string, after time.Duration)
}

type Runtime struct {
	Store       *db.CoreStore
	Lock        sync.Locker
	Emit        func(kind string, payload map[string]any)
	Status      Status
	Reads       Reads
	Setup       Setup
	Responder   Responder
	CLI         CLI
	Controller  Controller
	Maintenance Maintenance
	Turns       Turns
	Switcher    Switcher
	Respawn     func(ctx context.Context)
}

type Switcher interface {
	SwitchCandidate(ctx context.Context, next, reason string, resetAt *string) (bool, error)
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) {
	current.Store(&rt)
}

func Reset() {
	current.Store(nil)
}
