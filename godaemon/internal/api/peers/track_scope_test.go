package peers

import "testing"

func TestCandidateAndForkRankingIgnoreAnotherProjectsBusyCodex(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"a-away", "b-disabled", "z-here"} {
		w.bot(id, "executor", "kind='codex'")
		w.run(id, "working")
		w.relay("req-"+id, id, id, "answered", "infra", "1")
	}
	w.exec("UPDATE bots SET project_id='p2' WHERE id='a-away'")
	w.exec("UPDATE bots SET manager_use=0 WHERE id='b-disabled'")
	w.exec("UPDATE runs SET native_session_id=id")
	out := w.ok("z-here", "p1/peers?for=infra")
	rows := rowsOf(out, "candidates")
	if ids(rows) != "z-here b-disabled" || reasons(rows[1]) != "使用者已停用|額度未知|同 track|cache 熱" {
		t.Fatal(rows)
	}
	fork, ok := out["fork_suggestion"].(map[string]any)
	if !ok || fork["source_bot_id"] != "z-here" {
		t.Fatal(out)
	}
}
