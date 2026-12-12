package main

import "strings"

var knownFields = fieldSet(`
acceptance accountable_role acquired_at actor agy_kickstart_disabled alias all allowed approval_id approvals
assigned_bot_id assignee_bot_id assignee_name assignment_id assignments at attachments_json attempt_log
attempt_no attempts attempt_started_at auto_resend awaiting_review awaits_idle awaits_start backup_session_id
base_head_sha base_session_id bot_available bot_dedicated bot_deleted bot_id bot_ids bot_name bots bucket
busy_rounds by cached_input_tokens cancel capabilities categories check check_failed checkpoint checks claim
claim_id clear_after client_request_id close_reason code code_no comment completed_at conflict_since content
context_tokens conversation_id cost_usd created_at current_owner_bot_id current_version cwd decided_at
decided_by decision decisions deleted_at deliverable delivery delivery_verified deploy_sha deprecated detail
disabled dispatched_at dispatch_gen drafts due_at duplicate_of duration_ms effective effort enabled entries
entry_ids error evidence evidence_complete expects_review expires_at failed fence field finished_at
first_seen first_seen_at first_started_at followup_assignment_id follow_up_of foreground fork from_base
from_status gc_optin generation goal handback has_more has_text head_sha held herdr hit_ratio holder_bot_id
host id identical identity incidents includes_parent incomplete input_tokens intents issues japanese_output
jev_prob keep_warm key kind label last last_api_at last_error last_output_at last_reminded_at
last_reminded_count last_reminded_stage last_reminded_version last_seen last_seen_at leases ledger_items
legacy_closed limit line lines listen_ports local_checks low_confidence markdown_structure marker merge
merged_count merged_into_id message message_id messages mode model models name native_session_id
native_turn_id next_attempt_at next_before next_cursor next_due next_retry_at next_step note notes notify
number occurrences offset open open_claims_count ordinal origin orphaned outcome outcome_summary
output_tokens owned_by owner owner_boot owner_bot_id ownership pane_id panes parent_session_id
partially_untranslated payload_json project_id project_label promised_by_bot_id prompt prompt_version
publish_enabled publish_error purpose quota_retries quote read_only reason recent recent_claims record
records reject_detail rejected rejected_at rejected_translation relay_from relay_from_deleted relay_from_name
relay_from_project_id relay_request_id relay_unverified released_at reply_cjk reply_latin reply_message_id
reply_quote repo report_sent_at requester requester_unverified request_id request_reason resolved_at resource
result resume resume_at retired retried retros retry_count retry_deadline_mins retry_interval_mins rev review
review_role reviews rewound_at role rows rules run_id runner running_since same_as_final saved_input_tokens
scheduled_for schedule_id schedules scope scratch sent_via seq service session session_id sessions severity
slot_label source source_head source_message_id source_turn_id spec src_cjk src_latin started_at start_error
state status step subject_id suggestion summary tab_id target_bot_id target_commit terminal_snapshot text
text_truncated title tokens tokens_include_parent to_status translated_at translation triage truncated
turn_awaits_start turn_delivery turn_error turn_id turns turn_start_error turn_status tz unmatched
untranslated update updated_at url verdicts version via_cluster wait_for waiting_reason wait_since what when
who work_session_id workspace_id
cache_creation_input_tokens cache_read_input_tokens deploy_state entry_id manager_bot_id type verdict
`)

func fieldSet(list string) map[string]bool {
	out := map[string]bool{}
	for _, name := range strings.Fields(list) {
		out[name] = true
	}
	return out
}
