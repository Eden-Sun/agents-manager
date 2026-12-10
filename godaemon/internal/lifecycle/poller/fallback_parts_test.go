package poller

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func agyRec(i int, ty string, at time.Time, body map[string]any) string {
	source := "MODEL"
	if ty == "USER_INPUT" {
		source = "USER_EXPLICIT"
	}
	v := map[string]any{"step_index": i, "source": source, "type": ty, "status": "DONE", "created_at": at.UTC().Format("2006-01-02T15:04:05Z")}
	for k, val := range body {
		v[k] = val
	}
	out, _ := json.Marshal(v)
	return string(out)
}

func agyUser(i int, at time.Time, text string) string {
	return agyRec(i, "USER_INPUT", at, map[string]any{"content": fmt.Sprintf("<USER_REQUEST>\n%s\n</USER_REQUEST>\n<ADDITIONAL_METADATA>x</ADDITIONAL_METADATA>", text)})
}

func agyToolStep(i int, at time.Time) string {
	return agyRec(i, "PLANNER_RESPONSE", at, map[string]any{"tool_calls": []any{map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "git status", "toolSummary": "status"}}}, "input_tokens": 100, "cache_read_tokens": 900})
}

func agyAnswer(i int, at time.Time, text string) string {
	return agyRec(i, "PLANNER_RESPONSE", at, map[string]any{"content": text, "input_tokens": 100, "cache_read_tokens": 900})
}

func TestTheTranscriptVerdictNeedsAMatchingPromptAndAFreshLastRecord(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * time.Minute)
	sent := []string{"go on"}
	join := func(l ...string) string { return strings.Join(l, "\n") }

	done := join(agyUser(0, now, "go on"), agyToolStep(1, now), agyAnswer(2, now, "ok"))
	eq(t, AgyNativeFromTranscript(done, sent, now), AgyNative{Kind: AgyReply, Reply: "ok"}, "done")
	eq(t, AgyNativeFromTranscript(done, nil, now), AgyNative{Kind: AgyReply, Reply: "ok"}, "外部回合沒有送出的文字也能對上")

	other := join(agyUser(0, now, "something else"), agyAnswer(1, now, "ok"))
	eq(t, AgyNativeFromTranscript(other, sent, now), AgyNative{}, "最後一問不是這一回合的 prompt")

	working := join(agyUser(0, now, "go on"), agyToolStep(1, now))
	eq(t, AgyNativeFromTranscript(working, sent, now), AgyNative{Kind: AgyOngoing}, "working")

	stale := join(agyUser(0, old, "go on"), agyToolStep(1, old))
	eq(t, AgyNativeFromTranscript(stale, sent, now), AgyNative{}, "很久沒動的未完成回合不擋備援")

	eq(t, AgyNativeFromTranscript("", sent, now), AgyNative{}, "empty")
}

const partsSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('g','p','g','agy','h','1'), ('o','p','o','agy','h2','2');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','g','t'), ('e','o','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','g','running','working','2026-09-16T00:00:00.000Z');
`

func TestAgyHookRecentOnlyCountsAgyHooksInsideTheQuietWindow(t *testing.T) {
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, partsSeed)
	now := time.Now()
	insert := func(id, bot, provider string, at time.Time) {
		t.Helper()
		err := store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES (?,?,?,'http','{}',?)", id, bot, provider, at.UTC().Format(time.RFC3339))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	eq(t, AgyHookRecent(ctx, store, "g", now), false, "沒有 hook")
	insert("h1", "g", "agy", now.Add(-10*time.Minute))
	eq(t, AgyHookRecent(ctx, store, "g", now), false, "十分鐘前的 hook 已經安靜")
	insert("h2", "g", "claude", now.Add(-time.Second))
	eq(t, AgyHookRecent(ctx, store, "g", now), false, "別的 provider 不算")
	insert("h3", "o", "agy", now.Add(-time.Second))
	eq(t, AgyHookRecent(ctx, store, "g", now), false, "別的 bot 不算")
	insert("h4", "g", "agy", now.Add(-time.Minute))
	eq(t, AgyHookRecent(ctx, store, "g", now), true, "一分鐘前的 agy hook")
}

func TestLastAssistantMessageTakesTheNewestAssistantRowOfTheConversation(t *testing.T) {
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, partsSeed+`
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t2','c','r','web','completed','ok','2026-09-16T00:00:00.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES
 ('m1','c',NULL,'assistant','first','hook',0,'2026-09-16T00:00:01.000Z'),
 ('m2','c','t2','assistant','second','terminal_fallback',1,'2026-09-16T00:00:02.000Z'),
 ('m3','c',NULL,'user','later user','web',0,'2026-09-16T00:00:03.000Z'),
 ('m4','e',NULL,'assistant','other conv','hook',0,'2026-09-16T00:00:04.000Z');
`)
	var got *LastAssistant
	err := store.Read(func(q db.CoreConn) (err error) {
		got, err = LastAssistantMessage(ctx, q, "c")
		return err
	})
	if err != nil || got == nil {
		t.Fatalf("got %v err %v", got, err)
	}
	if got.ID != "m2" || got.Content != "second" || got.Source != "terminal_fallback" || !got.Incomplete || got.TurnID == nil || *got.TurnID != "t2" {
		t.Fatalf("got %+v", *got)
	}
	err = store.Read(func(q db.CoreConn) (err error) {
		got, err = LastAssistantMessage(ctx, q, "nope")
		return err
	})
	if err != nil || got != nil {
		t.Fatalf("empty conversation: %v %v", got, err)
	}
}

func TestRememberPaneCursorStoresRevisionAndTailHash(t *testing.T) {
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, partsSeed)
	text := strings.Repeat("x", 500) + "tail"
	err := store.Write(ctx, func(q db.CoreConn) error { return RememberPaneCursor(ctx, q, "r", 42, text) })
	if err != nil {
		t.Fatal(err)
	}
	var rev int64
	var hash string
	err = store.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, "SELECT last_read_revision, last_read_tail_hash FROM runs WHERE id='r'", nil, &rev, &hash)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, rev, int64(42), "revision")
	eq(t, hash, screen.TailHash(text), "hash")
	eq(t, screen.SliceAfterCursor(text+"\nnew", &hash), "\nnew", "游標之後")
}

func TestFallbackPartsSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	for path, wants := range map[string][]string{
		"../../../../crates/am-lifecycle/src/lifecycle/poller.rs": {sqlAgyHookRecent, sqlFallbackEmptyNative, sqlFallbackVerified, sqlFallbackErrorNative, sqlFallbackTurnError},
		"../../../../crates/am-base/src/db.rs":                    {sqlTurnUserContents},
		"../../../../crates/am-lifecycle/src/lifecycle/screen.rs": {sqlLastAssistantMessage, sqlRememberPaneCursor, sqlNoticeExists},
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(raw), `"`+want+`"`) {
				t.Errorf("%s no longer has %q", path, want)
			}
		}
	}
}
