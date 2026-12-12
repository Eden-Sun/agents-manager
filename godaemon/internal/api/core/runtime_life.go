package core

type LifeRuntime struct {
	Stop Stopper
	Bots BotLifecycle

	Inbox HookInbox
	Hooks HookSink

	Creation BotCreation
	Patching BotPatching

	Guards    DeleteGuards
	Intents   DeleteIntents
	Lifecycle DeleteLifecycle
	Cleanup   DeleteCleanup
}

func (rt LifeRuntime) ready() bool {
	return rt.Stop != nil && rt.Inbox != nil && rt.Hooks != nil
}
