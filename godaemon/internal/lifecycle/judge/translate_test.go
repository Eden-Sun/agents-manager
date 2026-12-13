package judge

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestTranslateFidelityAsksOnceBooksTheSlotAndFailsOpen(t *testing.T) {
	llm := &scriptedLLM{reply: noulReply(translateQuestion, 0.91)}
	svc, store, _ := newRig(t, llm)
	seedProject(t, store, "P1", "agents-manager")
	seedBot(t, store, "bot-tr", "P1", "tr", "codex", "", "")
	mustExec(t, store, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-tr','bot-tr',?)", seedTS)
	mustExec(t, store, "INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES ('msg-tr','conv-tr','assistant','hello','hook',?)", seedTS)
	bg := context.Background()
	if got := svc.EvaluateTranslateFidelity(bg, cfgFor(false, "P1"), "msg-tr", "hello", "你好"); got != nil || llm.count() != 0 {
		t.Fatal("關著就不問", got)
	}
	if got := svc.EvaluateTranslateFidelity(bg, cfgFor(true, "other"), "msg-tr", "hello", "你好"); got != nil || llm.count() != 0 {
		t.Fatal("專案不在名單就不問", got)
	}
	secret := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	got := svc.EvaluateTranslateFidelity(bg, cfgFor(true, "P1"), "msg-tr", "token "+secret, strings.Repeat("好", 7000))
	if got == nil || *got != 0.91 || llm.count() != 1 {
		t.Fatal(got, llm.count())
	}
	state := llm.bodies[0]["state"].(map[string]any)
	if strings.Contains(state["source"].(string), secret) || len([]rune(state["translation"].(string))) != translateChars {
		t.Fatal("送出前遮罩並截到 6000 字", state["source"])
	}
	var verdict, run, kind, matched string
	var prob *float64
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(bg, "SELECT regex_verdict, run_id, kind, matched_line, jev_is_live_ui FROM judge_shadow")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&verdict, &run, &kind, &matched, &prob)
	}); err != nil {
		t.Fatal(err)
	}
	if verdict != TranslateFidelityVerdict || run != "msg-tr" || kind != "codex" || len([]rune(matched)) != translateMatchedChars || prob == nil || *prob != 0.91 {
		t.Fatal(verdict, run, kind, len([]rune(matched)), prob)
	}
	llm.reply = func(map[string]any) ([]byte, error) { return nil, errors.New("jev down") }
	if got := svc.EvaluateTranslateFidelity(bg, cfgFor(true, "P1"), "msg-tr", "hello", "你好"); got != nil {
		t.Fatal("問不到就 fail-open", got)
	}
	if got := svc.EvaluateTranslateFidelity(bg, cfgFor(true, "*"), "missing", "hello", "你好"); got != nil {
		t.Fatal(got)
	}
}

func TestTranslateFidelityRequestAndSQLPinned(t *testing.T) {
	if translatePrompt != "Does the TRANSLATION convey the same meaning as the SOURCE, written in Traditional Chinese (Taiwan)? Minor wording choices, translated or kept proper nouns, and omitted English glosses are acceptable; missing or added content is not." ||
		translateQuestion != "is_faithful" || TranslateFidelityVerdict != "translate_fidelity" || translateChars != 6000 {
		t.Fatal("Jev 題目或常數漂移")
	}
	if translateMessageSQL != "SELECT b.id, b.project_id, p.label, b.kind FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN bots b ON b.id = c.bot_id LEFT JOIN projects p ON p.id = b.project_id WHERE m.id = ?" {
		t.Fatalf("translateMessageSQL = %q", translateMessageSQL)
	}
	b := TranslateRequestBody("jev-1", "s", "t")
	q := b["questions"].(map[string]any)[translateQuestion].(map[string]any)
	if b["model"] != "jev-1" || q["type"] != "noul" || q["instructions"].(map[string]any)["question"] != translatePrompt {
		t.Fatal(b)
	}
}
