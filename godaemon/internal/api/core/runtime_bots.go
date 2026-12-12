package core

type BotsRuntime struct {
	Prompt   Prompter
	Starting StartingPrompter
	Drafts   DraftSubmitter
	Queued   QueuedSender
	Withdraw Withdrawer
	Abandon  Abandoner
	Agents   AgentsReader

	Typist  Typist
	Draft   DraftReader
	Recheck Rechecker

	KeepWarm KeepWarmSkipper
	Compact  Compactor
	Suggest  SuggestionAccepter
	Terminal TerminalSource

	PendingLocal  PendingTranscripts
	PendingRemote PendingRemoteTail
	CodexAsync    CodexAsyncSnapshots
	Jev           JevHints
}

func (rt BotsRuntime) ready() bool {
	return rt.Prompt != nil && rt.Starting != nil && rt.Drafts != nil && rt.Queued != nil &&
		rt.Withdraw != nil && rt.Abandon != nil && rt.Agents != nil &&
		rt.Typist != nil && rt.Draft != nil && rt.Recheck != nil
}
