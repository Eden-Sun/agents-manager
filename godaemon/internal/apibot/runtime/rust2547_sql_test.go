package runtime

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func TestNativePromptAndFreshTargetSQLMatchTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	src := read("../../../../daemon/src/api_bot/native_prompt.rs")
	for name, query := range map[string]string{
		"sqlPromptBotValid": sqlPromptBotValid, "sqlPromptConversation": sqlPromptConversation, "sqlPromptNewConv": sqlPromptNewConv,
		"sqlPromptExisting": sqlPromptExisting, "sqlPromptUserRows": sqlPromptUserRows, "sqlPromptStoredReply": sqlPromptStoredReply,
		"sqlPromptRunBelongs": sqlPromptRunBelongs, "sqlPromptAssistants": sqlPromptAssistants, "sqlPromptRunningRun": sqlPromptRunningRun,
		"sqlPromptSessionOwner": sqlPromptSessionOwner, "sqlPromptInsertTurn": sqlPromptInsertTurn, "sqlPromptInsertMsg": sqlPromptInsertMsg,
		"sqlPromptReadback": sqlPromptReadback,
	} {
		for _, part := range strings.Split(query, kinds.APISQLList) {
			if !strings.Contains(src, part) {
				t.Errorf("native_prompt.rs drifted: %s", name)
			}
		}
	}
	if !strings.Contains(src, "api_kinds_sql!()") {
		t.Error("native_prompt.rs no longer splices the API kinds")
	}
	rt := read("../../../../daemon/src/api_bot/runtime.rs")
	base := read("../../../../crates/am-base/src/db.rs")
	const expiry = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', expires_at), expires_at)"
	if sqlFreshTarget != "SELECT id,generation,"+expiry+">? FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL" {
		t.Error("sqlFreshTarget is not the Rust template with ts_sql(\"expires_at\") spliced in")
	}
	if !strings.Contains(rt, `format!("SELECT id,generation,{expiry}>? FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL")`) ||
		!strings.Contains(rt, `crate::db::ts_sql("expires_at")`) || !strings.Contains(base, `format!("COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', {col}), {col})")`) {
		t.Error("runtime.rs or db.rs drifted: sqlFreshTarget")
	}
}
