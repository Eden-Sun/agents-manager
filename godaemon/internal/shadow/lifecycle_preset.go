package shadow

const LifecycleTimestampSlackMS = 500

var (
	lifecycleIgnoredTables   = []string{"supervisor_inbox", "supervisor_roles"}
	lifecycleIgnoredColumns  = []string{"runs.agent_status_since"}
	lifecycleIgnoredWSFields = []string{"run.agent_status_since"}
	lifecycleBackgroundWS    = []string{"supervisor_health"}
	lifecycleWriteTimestamps = []string{
		"hook_events.received_at", "hook_events.processed_at",
		"turns.created_at", "turns.completed_at", "turns.started_at", "turns.updated_at",
		"messages.created_at", "runs.transcript_baseline_at",
		"conversations.updated_at", "quota_cache.updated_at",
		"quota_cache.quota_json.updated_at", "quota_cache.quota_json.limit_hit.at", "quota_cache.quota_json.limit_hit.until",
		"runs.status_json.agm_state_at", "runs.subagent_json.at",
		"ws.turn_updated.turn.created_at", "ws.turn_updated.turn.completed_at", "ws.turn_updated.turn.started_at",
		"ws.message_added.message.created_at",
		"ws.bot_status.run.last_api_at", "ws.bot_status.run.status_json.agm_state_at", "ws.bot_status.run.subagent_json.at",
	}
)

func WithLifecyclePreset(o RunOptions) RunOptions {
	o.IgnoreDBTables = append(append([]string(nil), o.IgnoreDBTables...), lifecycleIgnoredTables...)
	o.IgnoreDBColumns = append(append([]string(nil), o.IgnoreDBColumns...), lifecycleIgnoredColumns...)
	o.IgnoreWSFields = append(append([]string(nil), o.IgnoreWSFields...), lifecycleIgnoredWSFields...)
	if o.BackgroundWSEvents == nil {
		o.BackgroundWSEvents = DefaultBackgroundWSEvents
	}
	o.BackgroundWSEvents = append(append([]string(nil), o.BackgroundWSEvents...), lifecycleBackgroundWS...)
	if o.WriteTimestampWhitelist == nil {
		o.WriteTimestampWhitelist = DefaultWriteTimestampFields
	}
	o.WriteTimestampWhitelist = append(append([]string(nil), o.WriteTimestampWhitelist...), lifecycleWriteTimestamps...)
	o.RemapULIDRefs = true
	if o.TimestampSlackMS == 0 {
		o.TimestampSlackMS = LifecycleTimestampSlackMS
	}
	return o
}
