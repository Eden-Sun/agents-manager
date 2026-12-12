package core

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const Group = "core"

type Runtime struct {
	Store     *db.CoreStore
	Tasks     ports.BgTasks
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
	KeepWarm  KeepWarmSkipper
	Compact   Compactor
	Suggest   SuggestionAccepter
	Terminal  TerminalSource
	Login     BotLogin
	LowPrio   LowPriorityPress
	Policy    relay.Policy
	Cluster   ClusterSource
	Sessions  HostSessions
	Reconcile HostReconciler
	Followups FollowupViewer

	PendingLocal  PendingTranscripts
	PendingRemote PendingRemoteTail
	CodexAsync    CodexAsyncSnapshots
	Jev           JevHints
	APIUsage      APIUsagePorts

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
	Relay      *relay.Deps
	Attach     AttachmentFiles
	Port       uint16

	APISessions APISessions

	Statuslines kidscache.StatuslineReader

	BotPromptPorts
}

var runtime atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("api/core: missing dependency")

func Configure(rt Runtime) error {
	if rt.Store == nil || rt.Tasks == nil || rt.Stop == nil || rt.Queued == nil || rt.Withdraw == nil || rt.Abandon == nil ||
		rt.Prompt == nil || rt.Starting == nil || rt.Drafts == nil || rt.Typist == nil || rt.Draft == nil ||
		rt.Inbox == nil || rt.Hooks == nil || rt.Agents == nil || rt.Recheck == nil {
		return ErrMissingDeps
	}
	runtime.Store(&rt)
	return nil
}

func reset() { runtime.Store(nil) }

func ready(h func(http.ResponseWriter, *http.Request, *Runtime)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := runtime.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt)
	})
}
