package core

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expectreq"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type Views interface {
	StateJSON(ctx context.Context) (map[string]any, error)
	ViewForBot(ctx context.Context, botID string) (map[string]any, error)
	HostBaseline(ctx context.Context) (HostBaselineView, error)
}

type HostBaselineView struct {
	OrphanSyncKeys []string
	Sync           map[string]string
}

type Hosts interface {
	RemoteCanonicalDir(ctx context.Context, host, path string) (dir string, known bool, err error)
}

type Relocation struct {
	Old, New, Host, Label, Home string
	Release                     func()
}

type Relocator interface {
	Authorize(ctx context.Context, botID *string) error
	Prepare(ctx context.Context, projectID, rawPath string) (*Relocation, error)
	RewriteDB(ctx context.Context, projectID string, r Relocation) error
}

type DeputyValidator interface {
	ValidateTarget(ctx context.Context, projectID string, expert bool, cfg relay.DeputyCfg) error
}

type ProjectHooks interface {
	DetectGitHub(ctx context.Context, projectID string)
	WithdrawDisabledSpecialists(ctx context.Context, projectID string)
	ReconcileHost(ctx context.Context, host string) error
}

type Runtime struct {
	Store      *db.CoreStore
	Emit       func(kind string, payload map[string]any)
	Config     ConfigWriter
	Views      Views
	Hosts      Hosts
	Relocator  Relocator
	Deputy     DeputyValidator
	Projects   ProjectHooks
	ExpertGate func(host string) sync.Locker
	Locks      ports.BotLock
	Guards     DeleteGuards
	Intents    DeleteIntents
	Lifecycle  DeleteLifecycle
	Cleanup    DeleteCleanup
	Creation   BotCreation
	Patching   BotPatching
	Bots       BotLifecycle
	Caller     func(r *http.Request) string

	Stop      Stopper
	Queued    QueuedSender
	Withdraw  Withdrawer
	Abandon   Abandoner
	Prompt    Prompter
	Starting  StartingPrompter
	Drafts    DraftSubmitter
	Typist    Typist
	Draft     DraftReader
	Inbox     HookInbox
	Hooks     HookSink
	Agents    AgentsReader
	Recheck   Rechecker
	Relay     relay.Policy
	Cluster   ClusterSource
	Sessions  HostSessions
	Reconcile HostReconciler
	Followups FollowupViewer
	Starter   MemberStarter
	Intercept Interceptor
	Requests  *expectreq.Store
	APICap    APICap
	APIStart  APIStarter
	APIPrompt APIPrompter
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) {
	current.Store(&rt)
}

func Reset() {
	current.Store(nil)
}
