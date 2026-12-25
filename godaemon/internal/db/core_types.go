package db

type Bot struct {
	ID                  string  `db:"id"`
	ProjectID           string  `db:"project_id"`
	Name                string  `db:"name"`
	Kind                string  `db:"kind"`
	Model               *string `db:"model"`
	Effort              *string `db:"effort"`
	Fast                int64   `db:"fast"`
	Persona             *string `db:"persona"`
	InstructionFiles    *string `db:"instruction_files,loose"`
	ArgsJSON            string  `db:"args_json"`
	Autostart           int64   `db:"autostart"`
	InjectHooks         int64   `db:"inject_hooks"`
	AutoApprove         int64   `db:"auto_approve"`
	Identity            *string `db:"identity"`
	EnvJSON             string  `db:"env_json"`
	ManagedBy           string  `db:"managed_by"`
	Cwd                 *string `db:"cwd"`
	HerdrSession        *string `db:"herdr_session"`
	ParentBotID         *string `db:"parent_bot_id"`
	HookToken           string  `db:"hook_token"`
	DeletedAt           *string `db:"deleted_at"`
	CreatedAt           string  `db:"created_at"`
	IsPrimary           int64   `db:"is_primary"`
	Position            int64   `db:"position,loose"`
	PrimaryPosition     int64   `db:"primary_position"`
	LaunchRev           *string `db:"launch_rev,loose"`
	Role                *string `db:"role"`
	ManagerUse          int64   `db:"manager_use"`
	Track               *string `db:"track"`
	RuntimeOverrideJSON *string `db:"runtime_override_json"`
	DeletedCfgJSON      *string `db:"deleted_cfg_json,loose"`
}

func (Bot) Table() string { return "bots" }

type Run struct {
	ID                    string  `db:"id"`
	BotID                 string  `db:"bot_id"`
	State                 string  `db:"state"`
	AgentStatus           string  `db:"agent_status"`
	WorkspaceID           *string `db:"workspace_id"`
	PaneID                *string `db:"pane_id"`
	TabID                 *string `db:"tab_id"`
	Adopted               int64   `db:"adopted"`
	AgentName             *string `db:"agent_name"`
	HerdrSession          *string `db:"herdr_session"`
	NativeSessionID       *string `db:"native_session_id"`
	TranscriptPath        *string `db:"transcript_path"`
	LastReadRevision      *int64  `db:"last_read_revision"`
	LastReadTailHash      *string `db:"last_read_tail_hash"`
	StartedAt             string  `db:"started_at"`
	EndedAt               *string `db:"ended_at"`
	RuntimeModel          *string `db:"runtime_model"`
	RuntimeEffort         *string `db:"runtime_effort"`
	RuntimeFast           *int64  `db:"runtime_fast"`
	RuntimeIdentity       *string `db:"runtime_identity"`
	ResumeSessionID       *string `db:"resume_session_id"`
	ResumeOutcome         *string `db:"resume_outcome"`
	AgentTitle            *string `db:"agent_title"`
	StatusLine            *string `db:"status_line"`
	StatusJSON            *string `db:"status_json"`
	UpdateNotice          *string `db:"update_notice"`
	TurnError             *string `db:"turn_error"`
	AgentStatusSince      *string `db:"agent_status_since"`
	SubagentJSON          *string `db:"subagent_json"`
	ExitReason            *string `db:"exit_reason,loose"`
	LiveRev               *string `db:"live_rev"`
	PaneTyped             int64   `db:"pane_typed,loose"`
	LaunchRev             *string `db:"launch_rev"`
	TerminalID            *string `db:"terminal_id"`
	TranscriptBaselineAt  *string `db:"transcript_baseline_at,loose"`
	Host                  *string `db:"host,loose"`
	HostGeneration        *int64  `db:"host_generation,loose"`
	CodexInstantInterrupt *int64  `db:"codex_instant_interrupt"`
	AgySendNow            *int64  `db:"agy_send_now"`
	RuntimeRolePolicy     *string `db:"runtime_role_policy"`
	DaemonURLInjected     int64   `db:"daemon_url_injected"`
	PolicyRev             *string `db:"policy_rev,loose"`
	CliVersion            *string `db:"cli_version"`
	LaunchModel           *string `db:"launch_model"`
	UpAt                  *string `db:"up_at"`
}

func (Run) Table() string { return "runs" }

type Turn struct {
	ID                  string  `db:"id"`
	ConversationID      string  `db:"conversation_id"`
	RunID               *string `db:"run_id"`
	Origin              string  `db:"origin"`
	Status              string  `db:"status"`
	Delivery            string  `db:"delivery"`
	ClientRequestID     *string `db:"client_request_id"`
	QueueClass          string  `db:"queue_class"`
	NativeSessionID     *string `db:"native_session_id"`
	NativeTurnID        *string `db:"native_turn_id"`
	CreatedAt           string  `db:"created_at"`
	CompletedAt         *string `db:"completed_at"`
	PromptText          *string `db:"prompt_text"`
	ComposerDraftProof  *string `db:"composer_draft_proof,loose"`
	ResendCount         int64   `db:"resend_count,loose"`
	DeliveryVerified    int64   `db:"delivery_verified"`
	FlushRetries        int64   `db:"flush_retries"`
	NextFlushAt         *string `db:"next_flush_at"`
	AutoResend          int64   `db:"auto_resend"`
	ClaimedFromQueue    int64   `db:"claimed_from_queue"`
	RolloutWaits        int64   `db:"rollout_waits"`
	RolloutWaitKey      *string `db:"rollout_wait_key"`
	DeliveredAt         *string `db:"delivered_at"`
	RestampPending      int64   `db:"restamp_pending,loose"`
	QuotaHold           *string `db:"quota_hold,loose"`
	AwaitsStart         int64   `db:"awaits_start"`
	StartError          *string `db:"start_error"`
	AwaitsIdle          int64   `db:"awaits_idle"`
	SourceEventID       *string `db:"source_event_id,loose"`
	CacheTTLSecs        int64   `db:"cache_ttl_secs,loose"`
	StopReason          *string `db:"stop_reason,loose"`
	ClaudeSubmitEventID *string `db:"claude_submit_event_id,loose"`
	AgyNotIdleAt        *int64  `db:"agy_not_idle_at,loose"`
}

func (Turn) Table() string { return "turns" }

type Message struct {
	Seq              int64   `db:"seq,rowid"`
	ID               string  `db:"id"`
	ConversationID   string  `db:"conversation_id"`
	TurnID           *string `db:"turn_id"`
	Role             string  `db:"role"`
	Content          string  `db:"content"`
	Source           string  `db:"source"`
	Incomplete       int64   `db:"incomplete"`
	TerminalSnapshot *string `db:"terminal_snapshot"`
	GroupID          *string `db:"group_id,loose"`
	AttachmentsJSON  *string `db:"attachments_json"`
	RelayFrom        *string `db:"relay_from"`
	CreatedAt        string  `db:"created_at"`
	UpdatedAt        *string `db:"updated_at"`
	RewoundAt        *string `db:"rewound_at"`
	RelayUnverified  int64   `db:"relay_unverified"`
	RelayTurnID      *string `db:"relay_turn_id,loose"`
	SentVia          *string `db:"sent_via"`
	KeepWarm         int64   `db:"keep_warm"`
	ReplyQuoteJSON   *string `db:"reply_quote_json"`
	RelayAuth        *string `db:"relay_auth,loose"`
}

func (Message) Table() string { return "messages" }

type Conversation struct {
	ID        string `db:"id"`
	BotID     string `db:"bot_id"`
	CreatedAt string `db:"created_at"`
}

func (Conversation) Table() string { return "conversations" }
