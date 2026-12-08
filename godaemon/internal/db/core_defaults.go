package db

func NewBot(id, projectID, name, kind, hookToken, createdAt string) Bot {
	return Bot{
		ID: id, ProjectID: projectID, Name: name, Kind: kind, HookToken: hookToken, CreatedAt: createdAt,
		Fast: 0, ArgsJSON: "[]", Autostart: 0, InjectHooks: 1, AutoApprove: 1, EnvJSON: "{}",
		ManagedBy: "user", IsPrimary: 0, Position: 0, PrimaryPosition: 0, ManagerUse: 1,
	}
}

func NewRun(id, botID, state, startedAt string) Run {
	return Run{
		ID: id, BotID: botID, State: state, AgentStatus: "unknown", StartedAt: startedAt,
		Adopted: 0, PaneTyped: 0, DaemonURLInjected: 0,
	}
}

func NewTurn(id, conversationID, origin, status, createdAt string) Turn {
	return Turn{
		ID: id, ConversationID: conversationID, Origin: origin, Status: status, CreatedAt: createdAt,
		Delivery: "pending", QueueClass: "user", ResendCount: 0, DeliveryVerified: 1, FlushRetries: 0,
		AutoResend: 1, ClaimedFromQueue: 0, RolloutWaits: 0, RestampPending: 0, AwaitsStart: 0,
		AwaitsIdle: 0, CacheTTLSecs: 300,
	}
}

func NewMessage(id, conversationID, role, content, source, createdAt string) Message {
	return Message{
		ID: id, ConversationID: conversationID, Role: role, Content: content, Source: source, CreatedAt: createdAt,
		Incomplete: 0, RelayUnverified: 0, KeepWarm: 0,
	}
}

func NewConversation(id, botID, createdAt string) Conversation {
	return Conversation{ID: id, BotID: botID, CreatedAt: createdAt}
}
