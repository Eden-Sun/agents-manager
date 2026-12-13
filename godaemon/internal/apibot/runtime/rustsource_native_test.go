package runtime

import (
	"testing"
)

func TestNativeStartAndRetireSQLMatchTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	for name, drifted := range map[string]bool{
		"sqlStartActiveRun":  sqlStartActiveRun != "SELECT id FROM runs WHERE bot_id=? AND state IN ('starting','running') LIMIT 1",
		"sqlStartSession":    sqlStartSession != "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL",
		"sqlStartInsertRun":  sqlStartInsertRun != "INSERT INTO runs(id,bot_id,state,agent_status,started_at,host) SELECT ?,b.id,'starting','unknown',?,'local' FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN ('claude-api','openai-api') AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND b.managed_by!='child' AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.bot_id=b.id AND r.state IN ('starting','running','stopping'))",
		"sqlStartRunExists":  sqlStartRunExists != "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=?)",
		"sqlRetireCandidate": sqlRetireCandidate != "SELECT s.bot_id,s.id,s.owner_run_id,s.owner_turn_id,s.generation,s.revision,s.expires_at,s.retired_at,b.deleted_at FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.id=? AND s.bot_id=? AND s.generation=? AND b.kind IN ('claude-api','openai-api') AND b.deleted_at IS NULL AND s.retired_at IS NULL",
		"sqlSessionExists":   sqlSessionExists != "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE id=?)",
		"sqlHasReceipt":      sqlHasReceipt != "SELECT EXISTS(SELECT 1 FROM api_bot_join_receipts WHERE session_id=?)",
		"sqlReceiptPage":     sqlReceiptPage != "SELECT j.turn_id,j.revision,j.generation,j.bot_id,j.run_id,j.outcome,j.state, EXISTS(SELECT 1 FROM runs r JOIN turns t ON t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id WHERE r.id=j.run_id AND r.bot_id=j.bot_id AND r.state IN ('stopped','exited') AND t.id=j.turn_id AND c.bot_id=j.bot_id AND t.delivery='ok' AND ((j.outcome='completed' AND t.status='completed' AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=1 AND EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.conversation_id=c.id AND m.role='assistant' AND m.source='transcript' AND m.incomplete=0 AND m.rewound_at IS NULL AND m.content=j.final_text)) OR (j.outcome IN ('failed','cancelled') AND t.status='failed' AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=0))) FROM api_bot_join_receipts j WHERE j.session_id=? AND (? IS NULL OR j.turn_id>?) ORDER BY j.turn_id LIMIT 64",
	} {
		if drifted {
			t.Errorf("drifted: %s", name)
		}
	}
}
