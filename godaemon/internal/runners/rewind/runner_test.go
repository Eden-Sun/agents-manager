package rewind

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	rw "github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	promptA      = "Remember the word APPLE. Reply with just OK."
	promptSecond = "Second prompt, line one.\nLine two mentions BANANA.\nReply with just OK."
	promptC      = "Now a third one about CHERRY."
)

const seed = `INSERT INTO projects(id,path,label,created_at) VALUES('p1','/p1','p1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','rw','claude','tok','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b2','p1','other','claude','tok2','t');`

type env struct {
	t      *testing.T
	store  *db.CoreStore
	runner *Runner
	events *[]map[string]any
	bot    string
	run    string
	conv   string
	ids    []string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	events := &[]map[string]any{}
	e := &env{t: t, store: store, events: events, bot: "b1"}
	e.runner = New(Deps{
		Store: store,
		Locks: appstate.NewBotLocks(),
		Emit: func(_ context.Context, kind string, payload map[string]any) {
			*events = append(*events, map[string]any{"kind": kind, "payload": payload})
		},
		Timing: fastTiming,
	})
	conv, err := db.EnsureConversationID(context.Background(), store, e.bot)
	if err != nil {
		t.Fatal(err)
	}
	e.conv = conv
	return e
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) scalar(query string, args ...any) string {
	e.t.Helper()
	var out sql.NullString
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out.String
}

func (e *env) startRun(session *string) {
	e.t.Helper()
	e.run = "run-" + e.bot
	e.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,native_session_id,started_at) VALUES(?,?,'running','idle','pane-1',?,'t')",
		e.run, e.bot, session)
}

func (e *env) insertMsgs(msgs ...[2]string) []string {
	e.t.Helper()
	var ids []string
	for _, m := range msgs {
		id := db.NewULID()
		e.exec("INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES(?,?,?,?,'hook','t')", id, e.conv, m[0], m[1])
		ids = append(ids, id)
	}
	return ids
}

func (e *env) turnFor(msgID, status string) string {
	e.t.Helper()
	turn := db.NewULID()
	e.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,prompt_text,created_at) VALUES(?,?,'web',?,'ok',NULL,'t')", turn, e.conv, status)
	e.exec("UPDATE messages SET turn_id = ? WHERE id = ?", turn, msgID)
	return turn
}

func (e *env) say(turnSession *string, text string) string {
	e.t.Helper()
	turn := db.NewULID()
	msg := db.NewULID()
	e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,native_session_id,created_at) VALUES(?,?,?,'web','completed','ok',?,?,'t')",
		turn, e.conv, e.run, text, turnSession)
	e.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'user',?,'web','t')", msg, e.conv, turn, text)
	return msg
}

func (e *env) rewound(ids []string) []bool {
	e.t.Helper()
	out := make([]bool, len(ids))
	for i, id := range ids {
		out[i] = e.scalar("SELECT rewound_at FROM messages WHERE id = ?", id) != ""
	}
	return out
}

func (e *env) rig(t *testing.T) []string {
	t.Helper()
	e.startRun(nil)
	e.ids = e.insertMsgs([2]string{"user", promptA}, [2]string{"assistant", "OK"}, [2]string{"user", promptSecond}, [2]string{"assistant", "OK"}, [2]string{"user", promptC}, [2]string{"assistant", "OK"})
	return e.ids
}

func (e *env) call(msgID string, pane rw.Pane) (Result, error) {
	return e.runner.Rewind(context.Background(), e.bot, msgID, pane, nil)
}

func (e *env) callClear(msgID string, pane rw.Pane, clear string) (Result, error) {
	return e.runner.Rewind(context.Background(), e.bot, msgID, pane, &clear)
}

func reasonOf(t *testing.T, err error) string {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want an LcError, got %v", err)
	}
	if lc.Kind == ports.LcNotFound {
		return "not_found"
	}
	r, _ := lc.Body["reason"].(string)
	return r
}

func kindOf(t *testing.T, err error) ports.LcErrorKind {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want an LcError, got %v", err)
	}
	return lc.Kind
}

func attachmentPrompt(text string, paths ...string) string {
	header := "附加圖片（請讀取這些檔案來查看）："
	if len(paths) == 1 {
		header = "附加圖片（請讀取這個檔案來查看）："
	}
	prefix := ""
	if text != "" {
		prefix = text + "\n\n"
	}
	return prefix + header + "\n" + strings.Join(paths, "\n")
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestARewindMarksThatMessageAndLaterAndReturnsItsText(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	out, err := e.call(ids[2], fake)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != promptSecond || out.Hidden != 4 || !out.PaneCleared {
		t.Fatalf("out = %+v", out)
	}
	if fake.restoredAt() != 1 {
		t.Fatalf("restored = %d", fake.restoredAt())
	}
	if got, want := e.rewound(ids), []bool{false, false, true, true, true, true}; !equalBools(got, want) {
		t.Fatalf("rewound = %v", got)
	}
	if e.scalar("SELECT pane_typed FROM runs WHERE id = ?", e.run) != "1" {
		t.Fatal("pane_typed should be marked")
	}
	if note := e.scalar("SELECT content FROM messages WHERE conversation_id = ? AND role = 'system' ORDER BY rowid DESC LIMIT 1", e.conv); !strings.Contains(note, "已倒回") {
		t.Fatalf("note = %q", note)
	}
	if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "already_rewound" {
		t.Fatalf("second rewind reason = %q", got)
	}
}

func errOf(_ Result, err error) error { return err }

func equalBools(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAUniqueAttachmentMessageCanRestoreWithHiddenPaths(t *testing.T) {
	for _, paths := range [][]string{{"/project/a.png"}, {"/project/a.png", "/project/b.png"}} {
		e := newEnv(t)
		e.rig(t)
		target := attachmentPrompt("look here", paths...)
		ids := e.insertMsgs([2]string{"user", target})
		hidden := strings.Join(strings.Split(target, "\n")[:3], "\n")
		fake := newFakeTUI([]string{promptA, promptSecond, promptC, target}, tuiFaults{confirmText: "[Image #1]" + hidden})
		if _, err := e.call(ids[0], fake); err != nil {
			t.Fatal(err)
		}
		if fake.restoredAt() != 3 {
			t.Fatalf("restored = %d", fake.restoredAt())
		}
	}
}

func TestSameBodyWithDifferentImagesDoesNotRestoreWithoutPathIdentity(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	older := attachmentPrompt("same body", "/project/a.png")
	target := attachmentPrompt("same body", "/project/b.png")
	ids := e.insertMsgs([2]string{"user", older}, [2]string{"user", target})
	fake := newFakeTUI([]string{promptA, promptSecond, promptC, older, target}, tuiFaults{confirmText: "[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）："})
	if got := reasonOf(t, errOf(e.call(ids[1], fake))); got != "text_mismatch" {
		t.Fatalf("reason = %q", got)
	}
	if fake.restoredAt() != -1 {
		t.Fatal("restore should not be pressed")
	}
	fake = newFakeTUI([]string{promptA, promptSecond, promptC, older, target}, tuiFaults{})
	if _, err := e.call(ids[1], fake); err != nil {
		t.Fatal(err)
	}
	if fake.restoredAt() != 4 {
		t.Fatalf("restored = %d", fake.restoredAt())
	}
}

func TestAnInterruptedAttachmentCannotShiftSkipToAnOlderDifferentImage(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	older := attachmentPrompt("same body", "/project/a.png")
	target := attachmentPrompt("same body", "/project/b.png")
	dropped := attachmentPrompt("same body", "/project/c.png")
	ids := e.insertMsgs([2]string{"user", older}, [2]string{"user", target}, [2]string{"user", dropped})
	e.turnFor(ids[2], "failed")
	fake := newFakeTUI([]string{promptA, promptSecond, promptC, older, target}, tuiFaults{confirmText: "[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）："})
	if got := reasonOf(t, errOf(e.call(ids[1], fake))); got != "text_mismatch" {
		t.Fatalf("reason = %q", got)
	}
	if fake.restoredAt() != -1 {
		t.Fatal("restore should not be pressed")
	}
	if n := e.scalar("SELECT COUNT(*) FROM messages WHERE rewound_at IS NOT NULL"); n != "0" {
		t.Fatalf("marked = %s", n)
	}
}

func TestAnInterruptedTargetIsAmbiguousEvenWithOnlyOneCliCandidate(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	older := attachmentPrompt("same body", "/project/a.png")
	target := attachmentPrompt("same body", "/project/b.png")
	ids := e.insertMsgs([2]string{"user", older}, [2]string{"user", target})
	e.turnFor(ids[1], "failed")
	fake := newFakeTUI([]string{promptA, promptSecond, promptC, older}, tuiFaults{confirmText: "[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）："})
	if got := reasonOf(t, errOf(e.call(ids[1], fake))); got != "text_mismatch" {
		t.Fatalf("reason = %q", got)
	}
	if fake.restoredAt() != -1 {
		t.Fatal("restore should not be pressed")
	}
}

func TestASecondRewindOfTheSameMessageDoesNotDriveThePaneAgain(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	second := make(chan error, 1)
	var once sync.Once
	var early error
	returnedEarly := false
	e.runner.d.BeforeRestore = func() {
		once.Do(func() {
			go func() {
				_, err := e.call(ids[2], fake)
				second <- err
			}()
			time.Sleep(100 * time.Millisecond)
			select {
			case early = <-second:
				returnedEarly = true
			default:
			}
		})
	}
	if _, err := e.call(ids[2], fake); err != nil {
		t.Fatal(err)
	}
	if returnedEarly {
		t.Fatalf("second rewind returned while the first still held the bot lock: %v", early)
	}
	select {
	case err := <-second:
		if got := reasonOf(t, err); got != "already_rewound" {
			t.Fatalf("second reason = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second rewind never finished after the first released the lock")
	}
	if fake.restoredAt() != 1 {
		t.Fatalf("restored = %d, want only one Restore", fake.restoredAt())
	}
}

func TestAFailedRewindMarksNothing(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{confirmText: "other"})
	if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "text_mismatch" {
		t.Fatalf("reason = %q", got)
	}
	if got := e.rewound(ids); !equalBools(got, make([]bool, 6)) {
		t.Fatalf("rewound = %v", got)
	}
}

func TestCodexAndGrokAreUnsupported(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	for _, kind := range []string{"codex", "grok"} {
		e.exec("UPDATE bots SET kind = ? WHERE id = ?", kind, e.bot)
		fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
		if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "unsupported_kind" {
			t.Fatalf("%s: reason = %q", kind, got)
		}
		if len(fake.keyLog()) != 0 {
			t.Fatal("no key should be pressed")
		}
	}
}

func TestABotFromTheUsersDefaultSessionIsNotDriven(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	e.exec("UPDATE bots SET herdr_session = 'default' WHERE id = ?", e.bot)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "default_session" {
		t.Fatalf("reason = %q", got)
	}
	if len(fake.keyLog()) != 0 {
		t.Fatal("observe only")
	}
}

func TestABusyBotIsRefusedBeforeAnyKey(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	for _, status := range []string{"working", "blocked"} {
		e.exec("UPDATE runs SET agent_status = ? WHERE id = ?", status, e.run)
		fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
		if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "not_idle" {
			t.Fatalf("%s: reason = %q", status, got)
		}
		if len(fake.keyLog()) != 0 {
			t.Fatal("no key")
		}
	}
	e.exec("UPDATE runs SET agent_status = 'idle' WHERE id = ?", e.run)
	e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,created_at) VALUES(?,?,?,'web','in_flight','t')", db.NewULID(), e.conv, e.run)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "not_idle" {
		t.Fatalf("in flight: reason = %q", got)
	}
	if len(fake.keyLog()) != 0 {
		t.Fatal("no key")
	}
	if got := e.rewound(ids); !equalBools(got, make([]bool, 6)) {
		t.Fatalf("rewound = %v", got)
	}
}

func TestMessagesThatCannotBeRewoundAreRefused(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	if got := kindOf(t, errOf(e.call("nope", fake))); got != ports.LcNotFound {
		t.Fatalf("kind = %s", got)
	}
	if got := reasonOf(t, errOf(e.call(ids[1], fake))); got != "not_a_user_message" {
		t.Fatalf("reason = %q", got)
	}
	_, err := e.runner.Rewind(context.Background(), "b2", ids[2], fake, nil)
	if kindOf(t, err) != ports.LcNotFound {
		t.Fatalf("other bot: %v", err)
	}
	if len(fake.keyLog()) != 0 {
		t.Fatal("no key")
	}
}

func TestAnOlderDuplicateIsFoundPastTheNewerOne(t *testing.T) {
	e := newEnv(t)
	e.startRun(nil)
	ids := e.insertMsgs([2]string{"user", promptA}, [2]string{"user", "again"}, [2]string{"user", promptSecond}, [2]string{"user", "again"})
	fake := newFakeTUI([]string{promptA, "again", promptSecond, "again"}, tuiFaults{})
	if _, err := e.call(ids[1], fake); err != nil {
		t.Fatal(err)
	}
	if fake.restoredAt() != 1 {
		t.Fatalf("restored = %d, want the first again", fake.restoredAt())
	}
}

func TestAPromptInterruptedBeforeAnyOutputRewindsByClearingItsRefill(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	ids := e.insertMsgs([2]string{"user", "pl"})
	e.turnFor(ids[0], "failed")
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: "pl"})
	out, err := e.call(ids[0], fake)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "pl" || out.Hidden != 1 || !out.PaneCleared {
		t.Fatalf("out = %+v", out)
	}
	if fake.composerText() != "" {
		t.Fatalf("composer = %q", fake.composerText())
	}
	if fake.restoredAt() != -1 {
		t.Fatal("Restore must not be pressed")
	}
	if got := e.rewound(e.ids); !equalBools(got, make([]bool, 6)) {
		t.Fatalf("earlier messages changed: %v", got)
	}

	e2 := newEnv(t)
	e2.rig(t)
	ids2 := e2.insertMsgs([2]string{"user", "pl"})
	e2.turnFor(ids2[0], "failed")
	fake2 := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	out2, err := e2.call(ids2[0], fake2)
	if err != nil {
		t.Fatal(err)
	}
	if out2.Text != "pl" {
		t.Fatalf("text = %q", out2.Text)
	}
}

func TestADroppedPromptFollowedByRealOnesRewindsToTheNextRealOne(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	ids := e.insertMsgs([2]string{"user", "pl"}, [2]string{"user", "later one"}, [2]string{"assistant", "OK"})
	e.turnFor(ids[0], "failed")
	e.turnFor(ids[1], "completed")
	fake := newFakeTUI([]string{promptA, promptSecond, promptC, "later one"}, tuiFaults{})
	out, err := e.call(ids[0], fake)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "pl" || out.Hidden != 3 {
		t.Fatalf("out = %+v", out)
	}
	if fake.restoredAt() != 3 {
		t.Fatalf("restored = %d, want 3", fake.restoredAt())
	}
}

func TestAPromptWithAReplyMissingFromTheMenuStillFails(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	turn := e.turnFor(ids[2], "failed")
	e.exec("UPDATE messages SET turn_id = ? WHERE id = ?", turn, ids[3])
	fake := newFakeTUI([]string{promptA, promptC}, tuiFaults{})
	if got := reasonOf(t, errOf(e.call(ids[2], fake))); got != "not_in_menu" {
		t.Fatalf("reason = %q", got)
	}
	if got := e.rewound(ids); !equalBools(got, make([]bool, 6)) {
		t.Fatalf("rewound = %v", got)
	}
}

func TestABusyComposerIsShownAndCanBeClearedOnRequest(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	ids := e.rig(t)
	busy := func() *fakeTUI {
		return newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: "half typed"})
	}

	fake := busy()
	_, err := e.call(ids[2], fake)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "composer_busy" || lc.Body["draft"] != "half typed" {
		t.Fatalf("err = %v", err)
	}
	log := logs.String()
	for _, want := range []string{"bot=rw", "reason=composer_busy", "composer_present=true", "composer_chars=10"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log missing %q: %s", want, log)
		}
	}
	if strings.Contains(log, "half typed") {
		t.Fatalf("draft leaked into log: %s", log)
	}
	if fake.composerText() != "half typed" {
		t.Fatal("no clear requested, composer must stay")
	}

	fake = busy()
	_, err = e.callClear(ids[2], fake, "something else")
	if !errors.As(err, &lc) || lc.Body["reason"] != "composer_changed" || lc.Body["draft"] != "half typed" {
		t.Fatalf("wrong expect: %v", err)
	}
	if fake.composerText() != "half typed" || len(fake.keyLog()) != 0 {
		t.Fatal("mismatched composer must not be touched")
	}

	for _, pair := range [][2]string{{"a  b", "a b"}, {"look here [Image #1]", "look here"}} {
		fake = newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: pair[0]})
		if got := reasonOf(t, errOf(e.callClear(ids[2], fake, pair[1]))); got != "composer_changed" {
			t.Fatalf("%q vs %q: reason = %q", pair[0], pair[1], got)
		}
		if fake.composerText() != pair[0] || len(fake.keyLog()) != 0 {
			t.Fatalf("%q vs %q: composer touched", pair[0], pair[1])
		}
	}

	fake = busy()
	out, err := e.callClear(ids[2], fake, "half typed")
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != promptSecond || fake.restoredAt() != 1 {
		t.Fatalf("out = %+v restored = %d", out, fake.restoredAt())
	}
	if got := e.rewound(ids); !equalBools(got, []bool{false, false, true, true, true, true}) {
		t.Fatalf("rewound = %v", got)
	}
}

func TestADraftWithABlankRowIsShownAndComparedWhole(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	draft := "first paragraph\n\nsecond paragraph the user never saw"
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: draft})
	_, err := e.call(ids[2], fake)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "composer_busy" || lc.Body["draft"] != draft {
		t.Fatalf("err = %v", err)
	}
	if got := reasonOf(t, errOf(e.callClear(ids[2], fake, "first paragraph"))); got != "composer_changed" {
		t.Fatalf("partial: reason = %q", got)
	}
	if fake.composerText() != draft || len(fake.keyLog()) != 0 {
		t.Fatal("partial must not clear")
	}
	out, err := e.callClear(ids[2], fake, draft)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != promptSecond || !out.PaneCleared {
		t.Fatalf("out = %+v", out)
	}
}

func TestComposerCASDistinguishesWideSpacesNBSPAndImagePlaceholders(t *testing.T) {
	twoImages := "[Image #1] [Image #2] compare these"
	for _, pair := range [][2]string{
		{"你好　世界", "你好 世界"},
		{"你好 世界", "你好　世界"},
		{twoImages, "[Image #1] compare these"},
		{twoImages, "[Image #2] [Image #1] compare these"},
		{twoImages, "[Image #1][Image #2] compare these"},
		{"line one\nline two", "line one line two"},
	} {
		e := newEnv(t)
		ids := e.rig(t)
		fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: pair[0]})
		if got := reasonOf(t, errOf(e.callClear(ids[2], fake, pair[1]))); got != "composer_changed" {
			t.Fatalf("current=%q expect=%q: reason = %q", pair[0], pair[1], got)
		}
		if fake.composerText() != pair[0] || len(fake.keyLog()) != 0 {
			t.Fatalf("current=%q expect=%q: composer touched", pair[0], pair[1])
		}
	}
	for _, same := range []string{"你好　世界", twoImages, "line one\r\nline two"} {
		e := newEnv(t)
		ids := e.rig(t)
		shown := strings.ReplaceAll(same, "\r\n", "\n")
		fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: shown})
		out, err := e.callClear(ids[2], fake, same)
		if err != nil {
			t.Fatalf("%q: %v", same, err)
		}
		if out.Text != promptSecond {
			t.Fatalf("%q: out = %+v", same, out)
		}
	}
}

func TestAForeignDraftMetWhileClearingADroppedRefillNeverReachesTheLog(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	e.rig(t)
	ids := e.insertMsgs([2]string{"user", "pl"})
	e.turnFor(ids[0], "failed")
	secret := "sk-live-0123456789abcdef password hunter2"
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{composer: secret})
	_, err := e.call(ids[0], fake)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "composer_busy" || lc.Body["draft"] != secret {
		t.Fatalf("err = %v", err)
	}
	if fake.composerText() != secret {
		t.Fatal("a foreign draft must stay")
	}
	log := logs.String()
	if !strings.Contains(log, "composer_present=true") || !strings.Contains(log, "composer_chars=") {
		t.Fatalf("log = %s", log)
	}
	for _, needle := range []string{"sk-live", "hunter2", "0123456789"} {
		if strings.Contains(log, needle) {
			t.Fatalf("draft leaked (%s): %s", needle, log)
		}
	}
}

func TestRewindingTheFirstPromptPinsAnEmptyConversationAndAMissingPromptPinsNothing(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	sid := "5e551011-0000-4000-8000-000000000002"
	path := writeTranscript(t, sid)
	e.exec("UPDATE runs SET native_session_id = ?, transcript_path = ? WHERE id = ?", sid, path, e.run)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	if _, err := e.call(ids[0], fake); err != nil {
		t.Fatal(err)
	}
	if n := e.scalar("SELECT COUNT(*) FROM rewind_anchors WHERE session_id = ? AND leaf_uuid IS NULL", sid); n != "1" {
		t.Fatalf("want an empty-conversation anchor, got %s", n)
	}

	e2 := newEnv(t)
	ids2 := e2.rig(t)
	fake2 := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	if _, err := e2.call(ids2[2], fake2); err != nil {
		t.Fatal(err)
	}
	if n := e2.scalar("SELECT COUNT(*) FROM rewind_anchors WHERE bot_id = ?", e2.bot); n != "0" {
		t.Fatalf("anchors = %s, want none without a transcript", n)
	}
}

func TestAPromptRevokedFromTheQueueIsNotCountedWhenSkippingSameFirstLines(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	ids := e.insertMsgs([2]string{"user", "again"}, [2]string{"assistant", "OK"}, [2]string{"user", "again"})
	revoked := e.turnFor(ids[2], "failed")
	e.exec("UPDATE turns SET delivery='failed' WHERE id=?", revoked)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC, "again"}, tuiFaults{})
	out, err := e.call(ids[0], fake)
	if err != nil {
		t.Fatal(err)
	}
	if fake.restoredAt() != 3 || out.Hidden != 3 {
		t.Fatalf("restored = %d out = %+v", fake.restoredAt(), out)
	}
}

func TestARevokedPromptDoesNotPushTheRewindToAnOlderIdenticalOne(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	ids := e.insertMsgs([2]string{"user", "again"}, [2]string{"assistant", "OK"}, [2]string{"user", "again"}, [2]string{"assistant", "OK"}, [2]string{"user", "again"})
	revoked := e.turnFor(ids[4], "failed")
	e.exec("UPDATE turns SET delivery='failed' WHERE id=?", revoked)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC, "again", "again"}, tuiFaults{})
	if _, err := e.call(ids[2], fake); err != nil {
		t.Fatal(err)
	}
	if fake.restoredAt() != 4 {
		t.Fatalf("restored = %d, want the second again", fake.restoredAt())
	}
}

func writeTranscript(t *testing.T, sid string) string {
	t.Helper()
	lines := []map[string]any{
		{"type": "user", "uuid": "u1", "parentUuid": nil, "sessionId": sid, "message": map[string]any{"role": "user", "content": promptA}},
		{"type": "assistant", "uuid": "a1", "parentUuid": "u1", "sessionId": sid, "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "OK"}}}},
		{"type": "user", "uuid": "u2", "parentUuid": "a1", "sessionId": sid, "message": map[string]any{"role": "user", "content": promptSecond}},
		{"type": "assistant", "uuid": "a2", "parentUuid": "u2", "sessionId": sid, "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "OK"}}}},
		{"type": "user", "uuid": "u3", "parentUuid": "a2", "sessionId": sid, "message": map[string]any{"role": "user", "content": promptC}},
		{"type": "assistant", "uuid": "a3", "parentUuid": "u3", "sessionId": sid, "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "OK"}}}},
		{"type": "last-prompt", "leafUuid": "a3", "sessionId": sid},
	}
	var b strings.Builder
	for _, l := range lines {
		j, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(j)
		b.WriteString("\n")
	}
	path := t.TempDir() + "/" + sid + ".jsonl"
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheNextResumeAfterARewindStartsFromTheRewindPoint(t *testing.T) {
	e := newEnv(t)
	ids := e.rig(t)
	sid := "5e551011-0000-4000-8000-000000000001"
	path := writeTranscript(t, sid)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE runs SET native_session_id = ?, transcript_path = ? WHERE id = ?", sid, path, e.run)
	fake := newFakeTUI([]string{promptA, promptSecond, promptC}, tuiFaults{})
	if _, err := e.call(ids[2], fake); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar("SELECT leaf_uuid FROM rewind_anchors WHERE session_id = ?", sid); got != "a1" {
		t.Fatalf("leaf = %q, want the parent of the rewound prompt", got)
	}
	if got := e.scalar("SELECT transcript_len FROM rewind_anchors WHERE session_id = ?", sid); got != strconv.Itoa(len(raw)) {
		t.Fatalf("transcript_len = %s", got)
	}
	rw.AnchorEnsure(context.Background(), e.store, sid)
	anchor := rw.AnchorLine(sid, ptr("a1"))
	if got := anchorLines(t, path); len(got) != 1 || got[0] != anchor {
		t.Fatalf("anchors = %v", got)
	}
	rw.AnchorEnsure(context.Background(), e.store, sid)
	if got := anchorLines(t, path); len(got) != 1 {
		t.Fatalf("a second resume must not write again: %v", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"user","uuid":"u4","parentUuid":"a1","message":{"role":"user","content":"new"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	rw.AnchorEnsure(context.Background(), e.store, sid)
	if n := e.scalar("SELECT COUNT(*) FROM rewind_anchors WHERE session_id = ?", sid); n != "0" {
		t.Fatalf("a new turn makes the anchor obsolete, rows = %s", n)
	}
}

func ptr(s string) *string {
	return &s
}

func anchorLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, `"rewound":true`) {
			out = append(out, l)
		}
	}
	return out
}

func TestACallStillOpenIsNotMarkedRewound(t *testing.T) {
	e := newEnv(t)
	e.rig(t)
	first := e.say(nil, promptA)
	for id, open := range map[string]string{"call:live": "true", "call:done": "false"} {
		e.exec("INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES(?,?,'system',?,'system','t')", id, e.conv, `{"type":"voice_call","open":`+open+`,"lines":[]}`)
	}
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := markRewound(context.Background(), q, e.conv, first, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := e.rewound([]string{first, "call:done", "call:live"}); !got[0] || !got[1] || got[2] {
		t.Fatalf("%v", got)
	}
}
