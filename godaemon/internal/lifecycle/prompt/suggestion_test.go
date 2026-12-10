package prompt

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptsuggestion"
)

const suggestion = "跑一次完整測試再收尾"

type statusRec struct {
	mu   sync.Mutex
	bots []string
}

func (r *statusRec) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bots = append(r.bots, string(bot))
	return nil
}

type suggEnv struct {
	*draftEnv
	store *promptsuggestion.Store
	ev    *statusRec
	a     *SuggestionAcceptor
}

func newSuggEnv(t *testing.T, painted string) *suggEnv {
	t.Helper()
	d := newDraftEnv(t, "claude", true)
	d.pane.suggestion = painted
	if painted != "" {
		d.logOnEnter(userEntry(painted))
	}
	e := &suggEnv{draftEnv: d, store: promptsuggestion.NewStore(), ev: &statusRec{}}
	a, err := NewSuggestionAcceptor(d.s, SuggestionDeps{Store: e.store, Events: e.ev})
	if err != nil {
		t.Fatal(err)
	}
	e.a = a
	return e
}

func (e *suggEnv) accept(text, crid string) (ports.PromptOut, error) {
	run := "r"
	return e.a.Accept(bg(), "b", text, &run, crid)
}

func (e *suggEnv) keys() string {
	var out []string
	for _, k := range e.pane.keys {
		out = append(out, strings.Join(k, "+"))
	}
	return strings.Join(out, ",")
}

func (e *suggEnv) count(table string) int64 {
	return scalarInt(e.t, e.store_(), "SELECT COUNT(*) FROM "+table+" WHERE conversation_id = 'c'")
}

func (e *suggEnv) store_() *db.CoreStore { return e.draftEnv.orchEnv.store }

func (e *suggEnv) remembered() (string, bool) { return e.store.Of("r") }

func ptrS(s string) *string { return &s }

func TestAWrappedSuggestionIsTheSameSentence(t *testing.T) {
	t.Parallel()
	eq(t, sameSentence("send to ann\na", "send to ann a"), true)
	eq(t, sameSentence("今天天\n氣很好", "今天天氣很好"), true)
}

func TestAWhitespaceOnlyEditIsAnotherSentence(t *testing.T) {
	t.Parallel()
	eq(t, sameSentence("send to anna", "send to ann a"), false)
	eq(t, sameSentence("send to ann  a", "send to ann a"), false)
}

func TestAcceptingPressesTabThenEnterAndRecordsOneWebTurn(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.store.Set("r", ptrS(suggestion))
	out, err := e.accept(suggestion, "c1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "ok", "claude 有 transcript 證據")
	eq(t, e.keys(), "tab,Enter", "對 pane 送的就是 Tab 與 Enter")
	eq(t, len(e.client.texts), 0, "一個字都沒打進去")
	eq(t, len(e.pane.composer) == 0 && e.pane.suggestion == "", true)
	eq(t, strings.Contains(strings.Join(e.pane.transcript, "\n"), suggestion), true)
	eq(t, e.count("turns"), int64(1), "一個回合")
	got := scalarString(t, e.store_(), "SELECT origin || '|' || delivery || '|' || prompt_text FROM turns WHERE id = ?", out.TurnID)
	eq(t, got, "web|ok|"+suggestion, "不是外部回合")
	eq(t, e.count("messages"), int64(1), "只記一則")
	msg := scalarString(t, e.store_(), "SELECT role || '|' || content || '|' || source || '|' || COALESCE(sent_via, 'NULL') FROM messages WHERE conversation_id = 'c'")
	eq(t, msg, "user|"+suggestion+"|web|NULL", "跟網頁送出的 prompt 一樣")
	_, has := e.remembered()
	eq(t, has, false, "用掉了就忘掉")
}

func TestARetryWithTheSameRequestIDDoesNotPressAgain(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	first, err := e.accept(suggestion, "c1")
	if err != nil {
		t.Fatal(err)
	}
	keys := e.keys()
	again, err := e.accept(suggestion, "c1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID, first.TurnID)
	eq(t, e.keys(), keys, "沒有多按")
	eq(t, e.count("turns"), int64(1))
}

func TestAChangedSuggestionIsRefusedWithoutAnyKey(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, "換成別句了")
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "suggestion_changed")
	body := lcBody(t, err)
	eq(t, body["suggestion"], any("換成別句了"))
	eq(t, body["sent"], any(false))
	eq(t, body["tab_sent"], any(false))
	eq(t, e.keys() == "" && len(e.client.texts) == 0, true)
	got, _ := e.remembered()
	eq(t, got, "換成別句了")
	eq(t, e.count("turns"), int64(0))
}

func TestAGoneSuggestionIsRefusedWithoutAnyKeyAndShowsATypedDraft(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, "")
	e.store.Set("r", ptrS(suggestion))
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "suggestion_gone")
	eq(t, lcBody(t, err)["tab_sent"], any(false))
	eq(t, e.keys(), "")
	_, has := e.remembered()
	eq(t, has, false, "網頁看到的那句不在了：帳也清掉")

	e.pane.composer = []string{"使用者自己打的字"}
	_, err = e.accept(suggestion, "c2")
	eq(t, conflictReason(t, err), "suggestion_gone")
	body := lcBody(t, err)
	eq(t, body["draft"], any("使用者自己打的字"))
	eq(t, strings.Join(body["draft_actions"].([]string), ","), "submit,clear")
	eq(t, e.keys(), "", "使用者的字一個鍵都不碰")
	eq(t, strings.Join(e.pane.composer, "|"), "使用者自己打的字")
}

func TestTheSuggestionGatesRefuseBeforeTab(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	other := "some-other-run"
	_, err := e.a.Accept(bg(), "b", suggestion, &other, "c1")
	eq(t, conflictReason(t, err), "run mismatch")
	eq(t, e.keys(), "")

	exec(t, e.store_(), "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t-fly','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z')")
	_, err = e.accept(suggestion, "c2")
	eq(t, conflictReason(t, err), "a turn is already in flight")
	eq(t, e.keys() == "" && e.pane.suggestion == suggestion, true, "灰字原封不動")

	g := newSuggEnv(t, suggestion)
	exec(t, g.store_(), "UPDATE bots SET kind='codex' WHERE id='b'")
	_, err = g.accept(suggestion, "c3")
	eq(t, conflictReason(t, err), "suggestion_unsupported")
	eq(t, g.keys(), "")

	_, err = g.accept("   ", "c4")
	eq(t, lcKind(err), ports.LcBad)
}

func TestABusyRunCannotAcceptAStaleSuggestion(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	exec(t, e.store_(), "UPDATE runs SET agent_status='working' WHERE id='r'")
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "agent is busy")
	eq(t, lcBody(t, err)["sent"], any(false))
	eq(t, e.keys(), "", "忙碌的 run 一個鍵都不按")
	eq(t, e.count("turns"), int64(0), "不建立回合")
}

func TestATabTheCLIIgnoresIsReportedAndNeverFollowedByEnter(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.pane.swallowTab = true
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "tab_not_accepted")
	eq(t, lcBody(t, err)["tab_sent"], any(true))
	eq(t, e.keys(), "tab", "只有 Tab：沒有 Enter、沒有 ctrl+c")
	eq(t, e.count("turns"), int64(0))
}

func TestABoxThatHoldsSomethingElseAfterTabIsLeftAlone(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.race("suggestion_before_tab", func() {
		e.pane.suggestion = ""
		e.pane.composer = []string{"他剛打的另一句"}
	})
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "draft_changed")
	body := lcBody(t, err)
	eq(t, body["draft"], any("他剛打的另一句"))
	eq(t, body["tab_sent"], any(true))
	eq(t, e.keys(), "tab", "不再按任何鍵")
	eq(t, strings.Join(e.pane.composer, "|"), "他剛打的另一句")
	eq(t, e.count("turns"), int64(0))
}

func TestWhenEnterIsRefusedAfterTabTheAcceptedTextIsClearedAgain(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.race("draft_before_enter", func() { e.pane.transcript = append(e.pane.transcript, "new output before Enter") })
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "draft_changed")
	body := lcBody(t, err)
	eq(t, body["tab_sent"], any(true))
	eq(t, body["suggestion_restored"], any(true))
	eq(t, e.keys(), "tab,ctrl+c", "沒有 Enter；多的那一句用 ctrl+c 還原")
	eq(t, len(e.pane.composer), 0, "回到乾淨的空框")
	eq(t, e.count("turns"), int64(0), "回合撤回")
	eq(t, e.count("messages"), int64(0))
}

func TestTheRestoreNeverClearsTextThatIsNotTheAcceptedSuggestion(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.race("draft_before_enter", func() { e.pane.composer = []string{"別人剛打的字"} })
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "draft_changed")
	eq(t, lcBody(t, err)["suggestion_restored"], any(false))
	eq(t, e.keys(), "tab", "沒有 Enter、沒有 ctrl+c")
	eq(t, strings.Join(e.pane.composer, "|"), "別人剛打的字")
}

func TestPreEnterFailureClearsAcceptedDraftAndLeavesNoTurn(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.store.Set("r", ptrS(suggestion))
	e.race("draft_before_turn_tx", func() {
		e.f.mu.Lock()
		e.f.windows = []window{{held: &ports.WindowHeld{Resource: "restart", Owner: "agm", ExpiresAt: "2099-01-01T00:00:00.000Z"}}}
		e.f.mu.Unlock()
	})
	_, err := e.accept(suggestion, "c-fault")
	var lc *ports.LcError
	if !errors.As(err, &lc) || !lc.IsRetryable() {
		t.Fatalf("expected retryable error, got %v", err)
	}
	keys := e.keys()
	eq(t, strings.Contains(keys, "tab"), true, "Tab 必須已送出")
	eq(t, strings.Contains(keys, "Enter"), false, "Enter 絕不可送出")
	eq(t, strings.Contains(keys, "ctrl+c"), true, "必須送出 ctrl+c 清框還原")
	eq(t, len(e.pane.composer), 0, "輸入框必須已清空")
	eq(t, e.count("turns"), int64(0), "不可殘留任何 turn")
	eq(t, e.count("messages"), int64(0), "不可殘留任何 message")
	inFlight, ierr := readInFlight(bg(), e.store_(), "r")
	eq(t, ierr == nil && inFlight == nil, true, "no in-flight turn")
	e.f.mu.Lock()
	e.f.windows = nil
	e.f.mu.Unlock()
	e.s.d.Draft.OnRace = nil
	if _, err := e.o.Prompt(bg(), "b", "下一則一般 prompt", "c-next"); err != nil {
		t.Fatalf("下一則一般 prompt 必須順利送出，不被草稿阻擋: %v", err)
	}
}

type failingOwed struct{ writingOwed }

func (failingOwed) Delivered(context.Context, ports.BotID, ports.TurnID, stop.DeliveryRecord) error {
	return errors.New("disk I/O error")
}

func TestPostEnterDeliveryFailureNeverClearsComposerOrInterruptsTurn(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.store.Set("r", ptrS(suggestion))
	e.o.d.Owed = failingOwed{e.o.d.Owed.(writingOwed)}
	_, err := e.accept(suggestion, "c-post-enter")
	if err == nil {
		t.Fatal("送達寫回失敗應回錯")
	}
	eq(t, e.keys(), "tab,Enter", "只有 Tab 與 Enter，絕無 ctrl+c")
	eq(t, e.count("turns"), int64(1), "回合必須保留在 DB 中")
}

func TestASuggestionAcceptorNeedsItsCollaborators(t *testing.T) {
	t.Parallel()
	_, err := NewSuggestionAcceptor(nil, SuggestionDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}

func TestDraftAndSuggestionSQLMatchesRust(t *testing.T) {
	t.Parallel()
	draft := rustSource(t, rustDir+"composer_draft.rs")
	for _, q := range []string{draftTurnSQL, draftMsgSQL, strings.TrimPrefix(unknownSQL, "SELECT id ")} {
		requireSQL(t, draft, q)
	}
	requireSQL(t, rustSource(t, "../../../../crates/am-base/src/db.rs"), setPaneTypedSQL)
	requireSQL(t, rustSource(t, rustDir+"suggestion.rs"), suggestionCridSQL)
}

func closedStore(t *testing.T) *db.CoreStore {
	t.Helper()
	_, path := shadowStore(t, "")
	live := t.TempDir()
	tpl, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db.Path(live), tpl, 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.NewCoreStore(conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestAnUnreadableTurnCountCountsAsOwnedAndNeverPressesCtrlC(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.store.Set("r", ptrS(suggestion))
	broken := closedStore(t)
	e.race("draft_before_enter", func() {
		e.pane.transcript = append(e.pane.transcript, "new output before Enter")
		e.o.d.Store = broken
	})
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "draft_changed")
	eq(t, lcBody(t, err)["suggestion_restored"], any(false), "讀不到回合計數就當回合已占用")
	eq(t, e.keys(), "tab", "沒有 Enter，也沒有 ctrl+c")
	eq(t, strings.Join(e.pane.composer, "|"), suggestion, "收下的那一句留在框裡")
	eq(t, e.a.turnOwned(bg(), "no-such-run", "c", "c1"), true, "count unreadable is owned")
}

func TestAReadableZeroTurnCountIsNotOwned(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	eq(t, e.a.turnOwned(bg(), "no-such-run", "c", "never-used"), false)
}

func TestAWrapBetweenASCIIAndCJKAddsNoSpace(t *testing.T) {
	t.Parallel()
	eq(t, sameSentence("send to\n安妮", "send to安妮"), true, "ASCII 接中文不補空白")
	eq(t, sameSentence("send to\n安妮", "send to 安妮"), false, "ASCII 接中文補了空白就不是同一句")
	eq(t, sameSentence("寄給\nann", "寄給ann"), true, "中文接 ASCII 不補空白")
	eq(t, sameSentence("寄給\nann", "寄給 ann"), false, "中文接 ASCII 補了空白就不是同一句")
}
