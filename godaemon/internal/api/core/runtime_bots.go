package core

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type PlanReader interface {
	PlanForAccount(quota.Identities, string, string, *string) (string, bool)
}

type BotsRuntime struct {
	Prompt   Prompter
	Starting StartingPrompter
	Drafts   DraftSubmitter
	Queued   QueuedSender
	Withdraw Withdrawer
	Abandon  Abandoner
	TurnNow  QueuedTurnSender
	Agents   AgentsReader
	BotPromptPorts

	Typist  Typist
	Draft   DraftReader
	Recheck Rechecker

	KeepWarm KeepWarmSkipper
	Compact  Compactor
	Suggest  SuggestionAccepter
	Terminal TerminalSource
	Login    BotLogin

	Attach AttachmentFiles

	PendingLocal  PendingTranscripts
	PendingRemote PendingRemoteTail
	CodexAsync    CodexAsyncSnapshots
	Jev           JevHints
	AnswerNotes   AnswerNoteInserter
	OnCall        func(bot string) bool

	APIUsage    APIUsagePorts
	APISessions APISessions

	Policy      relay.Policy
	Cluster     ClusterSource
	Picks       pickrules.Shadow
	Sessions    HostSessions
	Reconcile   HostReconciler
	Followups   FollowupViewer
	Statuslines kidscache.StatuslineReader
	Quotas      PlanReader
	Identities  quota.Identities
}

func (rt BotsRuntime) ready() bool {
	return rt.Prompt != nil && rt.Starting != nil && rt.Drafts != nil && rt.Queued != nil &&
		rt.Withdraw != nil && rt.Abandon != nil && rt.Agents != nil &&
		rt.Typist != nil && rt.Draft != nil && rt.Recheck != nil
}
