package runtime

import (
	"testing"
)

func TestNativePromptAndFreshTargetSQLMatchTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	for name, drifted := range map[string]bool{
		"sqlPromptBotValid":     sqlPromptBotValid != "SELECT EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN ('claude-api','openai-api') AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL)",
		"sqlPromptConversation": sqlPromptConversation != "SELECT id FROM conversations WHERE bot_id=?",
		"sqlPromptNewConv":      sqlPromptNewConv != "INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)",
		"sqlPromptExisting":     sqlPromptExisting != "SELECT id,delivery,prompt_text,run_id,status FROM turns WHERE conversation_id=? AND client_request_id=?",
		"sqlPromptUserRows":     sqlPromptUserRows != "SELECT id,content,source,attachments_json FROM messages WHERE turn_id=? AND role='user' LIMIT 2",
		"sqlPromptStoredReply":  sqlPromptStoredReply != "SELECT reply_quote_json FROM messages WHERE id=?",
		"sqlPromptRunBelongs":   sqlPromptRunBelongs != "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=?)",
		"sqlPromptAssistants":   sqlPromptAssistants != "SELECT source,incomplete,rewound_at,conversation_id FROM messages WHERE turn_id=? AND role='assistant' LIMIT 2",
		"sqlPromptRunningRun":   sqlPromptRunningRun != "SELECT r.id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN ('claude-api','openai-api') AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.state='running'",
		"sqlPromptSessionOwner": sqlPromptSessionOwner != "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL",
		"sqlPromptInsertTurn":   sqlPromptInsertTurn != "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,prompt_text,auto_resend,cache_ttl_secs) SELECT ?,?,?,'web','in_flight','pending',?,?,?,0,? WHERE EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id JOIN runs r ON r.bot_id=b.id JOIN conversations c ON c.bot_id=b.id WHERE b.id=? AND b.kind IN ('claude-api','openai-api') AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.id=? AND r.state='running' AND c.id=?) AND NOT EXISTS(SELECT 1 FROM relay_requests WHERE id=? AND state<>'pending')",
		"sqlPromptInsertMsg":    sqlPromptInsertMsg != "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,reply_quote_json,created_at) VALUES(?,?,?,'user',?,'web',?,?)",
		"sqlPromptReadback":     sqlPromptReadback != "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN messages m ON m.turn_id=t.id AND m.conversation_id=c.id WHERE t.id=? AND t.run_id=? AND t.client_request_id=? AND c.bot_id=? AND m.id=? AND m.role='user' AND m.content=?)",
	} {
		if drifted {
			t.Errorf("drifted: %s", name)
		}
	}
	const expiry = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', expires_at), expires_at)"
	if sqlFreshTarget != "SELECT id,generation,"+expiry+">? FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL" {
		t.Error("sqlFreshTarget is not the ts_sql template with the expiry spliced in")
	}
}
