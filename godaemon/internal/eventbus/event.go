package eventbus

import (
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	KindAgyKickstart                = "agy_kickstart"
	KindAgyKickstartPrefsChanged    = "agy_kickstart_prefs_changed"
	KindBaseSnapshotProgress        = "base_snapshot_progress"
	KindBotChanged                  = "bot_changed"
	KindBotRead                     = "bot_read"
	KindBotShareChanged             = "bot_share_changed"
	KindBotStatus                   = "bot_status"
	KindBotsRestartDone             = "bots_restart_done"
	KindBotsRestartProgress         = "bots_restart_progress"
	KindBuildSlotsUpdated           = "build_slots_updated"
	KindCapabilityProbe             = "capability_probe"
	KindCliUpdateDone               = "cli_update_done"
	KindCliUpdateProgress           = "cli_update_progress"
	KindCodexResetUpdated           = "codex_reset_updated"
	KindComposerDraft               = "composer_draft"
	KindDaemonStatus                = "daemon_status"
	KindDeployWait                  = "deploy_wait"
	KindDraftUpdated                = "draft_updated"
	KindHerdrIntegrationAutoInstall = "herdr_integration_auto_install"
	KindHerdrRecoveryDone           = "herdr_recovery_done"
	KindHerdrUpdateDone             = "herdr_update_done"
	KindHerdrUpdateProgress         = "herdr_update_progress"
	KindHookFenced                  = "hook_fenced"
	KindHostChanged                 = "host_changed"
	KindIdentitiesChanged           = "identities_changed"
	KindIdentityPrefsChanged        = "identity_prefs_changed"
	KindKindPrefsChanged            = "kind_prefs_changed"
	KindLedgerUpdated               = "ledger_updated"
	KindMeeting                     = "meeting"
	KindMeetingCaption              = "meeting_caption"
	KindMeetingUpcoming             = "meeting_upcoming"
	KindMemUpdated                  = "mem_updated"
	KindMessageAdded                = "message_added"
	KindMessagesRewound             = "messages_rewound"
	KindPanesChanged                = "panes_changed"
	KindPendingQuestionHint         = "pending_question_hint"
	KindPreviewChanged              = "preview_changed"
	KindProjectChanged              = "project_changed"
	KindQuotaUpdated                = "quota_updated"
	KindResync                      = "resync"
	KindScheduleNotice              = "schedule_notice"
	KindSchedulesChanged            = "schedules_changed"
	KindSupervisorChanged           = "supervisor_changed"
	KindSupervisorHealth            = "supervisor_health"
	KindToolInstallDone             = "tool_install_done"
	KindTurnProgress                = "turn_progress"
	KindTurnUpdated                 = "turn_updated"
	KindUpdateChainDone             = "update_chain_done"
	KindUpdateChainProgress         = "update_chain_progress"
	KindUpdateRestartChanged        = "update_restart_changed"
	KindUpstreamUpdate              = "upstream_update"
)

var Kinds = []string{
	KindAgyKickstart, KindAgyKickstartPrefsChanged, KindBaseSnapshotProgress, KindBotChanged, KindBotRead,
	KindBotShareChanged, KindBotStatus, KindBotsRestartDone, KindBotsRestartProgress, KindBuildSlotsUpdated,
	KindCapabilityProbe, KindCliUpdateDone, KindCliUpdateProgress, KindCodexResetUpdated, KindComposerDraft,
	KindDaemonStatus, KindDeployWait, KindDraftUpdated, KindHerdrIntegrationAutoInstall, KindHerdrRecoveryDone,
	KindHerdrUpdateDone, KindHerdrUpdateProgress, KindHookFenced, KindHostChanged, KindIdentitiesChanged,
	KindIdentityPrefsChanged, KindKindPrefsChanged, KindLedgerUpdated, KindMeeting, KindMeetingCaption, KindMeetingUpcoming, KindMemUpdated, KindMessageAdded,
	KindMessagesRewound, KindPanesChanged, KindPendingQuestionHint, KindPreviewChanged, KindProjectChanged,
	KindQuotaUpdated, KindResync, KindScheduleNotice, KindSchedulesChanged, KindSupervisorChanged,
	KindSupervisorHealth, KindToolInstallDone, KindTurnProgress, KindTurnUpdated, KindUpdateChainDone,
	KindUpdateChainProgress, KindUpdateRestartChanged, KindUpstreamUpdate,
}

func IsEphemeral(kind string) bool {
	return kind == KindMeeting || kind == KindMeetingCaption || kind == KindMeetingUpcoming || kind == KindTurnProgress || kind == KindBuildSlotsUpdated
}

type WsEvent struct {
	Seq  ports.EventSeq
	Kind string
	data []byte
}

func (e WsEvent) Data() []byte { return append([]byte(nil), e.data...) }

func (e WsEvent) Wire() []byte {
	b := make([]byte, 0, len(e.data)+len(e.Kind)+40)
	b = append(b, `{"seq":`...)
	b = strconv.AppendUint(b, e.Seq, 10)
	b = append(b, `,"type":`...)
	b = appendString(b, e.Kind)
	b = append(b, `,"data":`...)
	b = append(b, e.data...)
	return append(b, '}')
}

func (e WsEvent) DecoratedWire(decorate func(data map[string]any)) []byte {
	if e.Kind != KindMessageAdded {
		return e.Wire()
	}
	data, err := decodeJSON(e.data)
	if err != nil {
		return e.Wire()
	}
	if m, ok := data.(map[string]any); ok && decorate != nil {
		decorate(m)
		scrub(m, false)
	}
	b := append(make([]byte, 0, len(e.data)+64), `{"data":`...)
	b = appendJSON(b, data)
	b = append(b, `,"seq":`...)
	b = strconv.AppendUint(b, e.Seq, 10)
	b = append(b, `,"type":`...)
	b = appendString(b, e.Kind)
	return append(b, '}')
}

func PingFrame() []byte { return []byte(`{"type":"ping"}`) }

func ResyncFrame(seq ports.EventSeq) []byte {
	b := strconv.AppendUint([]byte(`{"seq":`), seq, 10)
	return append(b, `,"type":"resync"}`...)
}
