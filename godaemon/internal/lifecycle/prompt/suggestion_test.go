package prompt

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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
	eq(t, body["retryable"], any(true))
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
	eq(t, body["retryable"], any(true))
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

func TestASuggestionAcceptorNeedsEachCollaborator(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	for name, d := range map[string]SuggestionDeps{"store": {Events: e.ev}, "events": {Store: e.store}} {
		if _, err := NewSuggestionAcceptor(e.s, d); !errors.Is(err, ErrMissingDeps) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	_, err := NewSuggestionAcceptor(nil, SuggestionDeps{Store: e.store, Events: e.ev})
	eq(t, errors.Is(err, ErrMissingDeps), true, "no submitter")
}

func TestSquashAndSameSentenceEdges(t *testing.T) {
	t.Parallel()
	eq(t, squash(" a\tb\nc "), "abc", "all whitespace goes")
	eq(t, sameSentence("send to\n\nann", "send to ann"), true, "blank rows are skipped")
	eq(t, sameSentence("a\n\u007f", "a \u007f"), true, "DEL is ASCII")
	eq(t, sameSentence("a\n\u0080", "a\u0080"), true, "U+0080 is not ASCII")
	eq(t, sameSentence("\x00\nb", "\x00 b"), true, "NUL counts as a last rune")
	eq(t, sameSentence("ab\ncd", "ab cd"), true, "the last rune of the row, not the first")
	eq(t, sameSentence("a中\nb", "a中b"), true, "a row ending in CJK adds no space")
	eq(t, sameSentence("send to ann", "  send to ann\n"), true, "the expected sentence is trimmed")
}

func TestAcceptRefusesBeforeAnyKeyOnEveryEarlyGate(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	_, err := e.accept(suggestion, "  ")
	eq(t, lcKind(err), ports.LcBad, "empty request id")

	_, err = e.a.Accept(bg(), "nobody", suggestion, nil, "c1")
	eq(t, lcKind(err), ports.LcNotFound, "no such bot")
	exec(t, e.store_(), "UPDATE bots SET deleted_at='2026-01-01T00:00:00.000Z' WHERE id='b'")
	_, err = e.accept(suggestion, "c1")
	eq(t, lcKind(err), ports.LcNotFound, "deleted bot")
	exec(t, e.store_(), "UPDATE bots SET deleted_at=NULL, kind='codex' WHERE id='b'")
	_, err = e.accept(suggestion, "c1")
	eq(t, lcBody(t, err)["sent"], any(false), "unsupported kind says not sent")
	exec(t, e.store_(), "UPDATE bots SET kind='claude' WHERE id='b'")

	other := "other-run"
	_, err = e.a.Accept(bg(), "b", suggestion, &other, "c1")
	eq(t, lcBody(t, err)["sent"], any(false), "run mismatch says not sent")

	e.runs.clientErr, e.runs.calls, e.runs.failOn = errors.New("no client"), 0, 2
	_, err = e.accept(suggestion, "c1")
	eq(t, err != nil && err.Error() == "no client", true, "the client for the keys is gone")
	e.runs.clientErr, e.runs.failOn = nil, 0

	e.client.failReads = map[int]bool{e.client.reads + 2: true}
	_, err = e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "composer_unreadable", "the suggestion screen is unreadable")
	eq(t, lcBody(t, err)["sent"], any(false), "the read after the gates")
	e.client.failReads = nil

	exec(t, e.store_(), "UPDATE runs SET pane_id=NULL WHERE id='r'")
	_, err = e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "no_pane_to_type_into", "no pane")
	eq(t, lcBody(t, err)["retryable"], any(true), "retryable")
	eq(t, e.keys(), "", "no key on any early gate")
	eq(t, e.count("turns"), int64(0), "no turn")
}

func TestAcceptRefusesWhenTheBotCannotBeRead(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.o.d.Store = closedStore(t)
	_, err := e.accept(suggestion, "c1")
	eq(t, lcKind(err), ports.LcUpstream, "db unreadable is upstream, not not-found")
	eq(t, e.keys(), "")
}

func TestAcceptNeedsTheBotLock(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	ctx, cancel := context.WithCancel(bg())
	cancel()
	held, err := e.o.d.Locks.LockBot(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	run := "r"
	_, err = e.a.Accept(ctx, "b", suggestion, &run, "c1")
	eq(t, err != nil, true, "lock not taken")
	eq(t, e.keys(), "")
}

func TestTheWebIsToldWhenTheRememberedSuggestionChanges(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, "換成別句了")
	_, _ = e.accept(suggestion, "c1")
	eq(t, len(e.ev.bots), 1, "changed: pushed")
	_, _ = e.accept(suggestion, "c2")
	eq(t, len(e.ev.bots), 1, "same changed sentence: not pushed again")

	g := newSuggEnv(t, "")
	_, _ = g.accept(suggestion, "c1")
	eq(t, len(g.ev.bots), 0, "nothing remembered: nothing to push")
	g.store.Set("r", ptrS(suggestion))
	_, _ = g.accept(suggestion, "c2")
	eq(t, len(g.ev.bots), 1, "gone: pushed once")
	gone := lcBody(t, mustErr(g.accept(suggestion, "c3")))
	eq(t, gone["tab_sent"], any(false), "gone says no Tab")
	eq(t, gone["retryable"], any(true), "gone is retryable")

	h := newSuggEnv(t, suggestion)
	if _, err := h.accept(suggestion, "c1"); err != nil {
		t.Fatal(err)
	}
	eq(t, len(h.ev.bots), 0, "nothing remembered before Tab: no push")
	k := newSuggEnv(t, suggestion)
	k.store.Set("r", ptrS(suggestion))
	if _, err := k.accept(suggestion, "c1"); err != nil {
		t.Fatal(err)
	}
	eq(t, len(k.ev.bots), 1, "forgotten after Tab: pushed once")
}

func mustErr(_ ports.PromptOut, err error) error { return err }

func TestARefusedTabKeyStopsEverything(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.store.Set("r", ptrS(suggestion))
	e.pane.keyErr = errors.New("herdr down")
	_, err := e.accept(suggestion, "c1")
	eq(t, lcKind(err), ports.LcUpstream, "upstream")
	_, has := e.remembered()
	eq(t, has, true, "nothing accepted: still remembered")
	eq(t, e.count("turns"), int64(0))
}

func TestAfterTabTheBoxIsReadTwiceAtMost(t *testing.T) {
	t.Parallel()
	f := newSuggEnv(t, suggestion)
	f.pane.swallowTab = true
	f.pane.afterTab = func(p *draftPane) {
		at := p.reads
		p.readFail = func(n int) bool { return n > at+2 }
	}
	_, err := f.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "tab_not_accepted", "exactly two reads after Tab")

	g := newSuggEnv(t, suggestion)
	g.pane.swallowTab = true
	reads := 0
	g.pane.afterTab = func(p *draftPane) {
		reads = p.reads
		p.readFail = func(n int) bool {
			if n == reads+2 {
				p.composer = []string{suggestion}
			}
			return false
		}
	}
	out, err := g.accept(suggestion, "c1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "ok", "a Tab that lands on the second read is accepted")
	eq(t, g.keys(), "tab,Enter")
}

func TestAnUnreadableBoxAfterTabIsReportedWithTabSent(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.pane.afterTab = func(p *draftPane) { p.readFail = func(int) bool { return true } }
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "composer_unreadable")
	eq(t, lcBody(t, err)["tab_sent"], any(true), "read error")
	eq(t, e.keys(), "tab")

	g := newSuggEnv(t, suggestion)
	g.pane.afterTab = func(p *draftPane) { p.screen = "just some output\n" }
	_, err = g.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "composer_unreadable")
	eq(t, lcBody(t, err)["tab_sent"], any(true), "no composer")
	eq(t, g.keys(), "tab")
}

func TestACancelAfterTabStillSubmitsOnce(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	cut, at := false, -1
	e.race("suggestion_before_tab", func() { cut = true })
	e.pane.afterTab = func(p *draftPane) { at = p.reads }
	run := "r"
	_, err := e.a.Accept(cutCtx{bg(), &cut}, "b", suggestion, &run, "c1")
	eq(t, err, nil, "a cancel after the lock no longer aborts the submit")
	if e.pane.reads <= at {
		t.Fatalf("the box must still be read after the tab settle: reads=%d at=%d", e.pane.reads, at)
	}
	eq(t, e.keys(), "tab,Enter", "Tab then exactly one Enter despite the cancel")
	eq(t, e.count("turns"), int64(1))
}

func TestACancelBeforeTheLockSendsNothing(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	cut := true
	run := "r"
	_, err := e.a.Accept(cutCtx{bg(), &cut}, "b", suggestion, &run, "c1")
	eq(t, lcKind(err), ports.LcUpstream, "upstream")
	eq(t, e.keys(), "", "no keys at all when cancelled before the lock")
	eq(t, e.count("turns"), int64(0))
}

func TestAnInFlightOrRecordedTurnIsOwnedSoTheBoxIsNotCleared(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	eq(t, e.a.turnOwned(bg(), "r", "c", "none"), false, "nothing owns it")
	exec(t, e.store_(), "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at) VALUES ('t-done','c','web','completed','ok','c-one','2026-01-01T00:00:00.000Z')")
	eq(t, e.a.turnOwned(bg(), "r", "c", "c-one"), true, "one recorded turn is enough")
	exec(t, e.store_(), "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t-fly','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z')")
	eq(t, e.a.turnOwned(bg(), "r", "c", "none"), true, "an in-flight turn owns it")
}

type cutCtx struct {
	context.Context
	cut *bool
}

var cutDone = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

func (c cutCtx) Done() <-chan struct{} {
	if *c.cut {
		return cutDone
	}
	return c.Context.Done()
}

func (c cutCtx) Err() error {
	if *c.cut {
		return context.Canceled
	}
	return c.Context.Err()
}

func TestEachReadAfterTabWaitsSevenHundredMilliseconds(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.pane.swallowTab = true
	clock := e.s.d.Draft.Clock.(*autoClock)
	var at ports.MonoTime
	e.pane.afterTab = func(*draftPane) { at = clock.MonoNow() }
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "tab_not_accepted")
	eq(t, clock.Since(at), 1400*time.Millisecond, "two settles of 700ms after Tab")
}

func TestAnErrorAfterEnterNeverClearsTheBoxEvenWithoutATurn(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	e.pane.onEnter = func() {
		e.pane.composer = []string{suggestion}
		exec(t, e.store_(), "DELETE FROM messages WHERE conversation_id='c'; DELETE FROM turns WHERE conversation_id='c'")
	}
	_, err := e.accept(suggestion, "c1")
	if err == nil {
		t.Fatal("the turn vanished after Enter")
	}
	eq(t, strings.Contains(e.keys(), "ctrl+c"), false, "Enter may have been sent: never ctrl+c："+e.keys())
	eq(t, strings.Contains(err.Error(), "suggestion_restored"), false, "returned as is")
	eq(t, strings.Join(e.pane.composer, "|"), suggestion, "the box is left alone")
}

func TestASuggestionThatDiffersOnlyInSpacingIsTabbedButNeverEntered(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, "send to anna")
	_, err := e.accept("send to ann a", "c1")
	eq(t, conflictReason(t, err), "draft_changed", "spacing is ignored before Tab and compared before Enter")
	body := lcBody(t, err)
	eq(t, body["draft"], any("send to anna"))
	eq(t, body["tab_sent"], any(true))
	eq(t, body["sent"], any(false))
	eq(t, e.keys(), "tab", "no Enter for a sentence that is not the expected one")
	eq(t, strings.Join(e.pane.composer, "|"), "send to anna")
	eq(t, e.count("turns"), int64(0))
}

func TestAGoneSuggestionOverABoxThatIsNotAComposerCarriesNoDraft(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, "")
	e.pane.screen = "some output\n❯ 半截字\n"
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "suggestion_gone")
	eq(t, lcBody(t, err)["draft"], nil, "only a box that reads as non-empty carries its draft")
	eq(t, e.keys(), "")
}

type countingOwed struct {
	writingOwed
	settles *int
	err     error
}

func (c countingOwed) SettleLocked(context.Context, ports.BotID) error {
	*c.settles++
	return c.err
}

func TestAcceptSettlesWhatIsOwedFirstAndCarriesOnWhenThatFails(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, "換成別句了")
	settles := 0
	e.o.d.Owed = countingOwed{e.o.d.Owed.(writingOwed), &settles, errors.New("still owed")}
	e.f.settleErr = errors.New("still interrupted")
	_, err := e.accept(suggestion, "c1")
	eq(t, conflictReason(t, err), "suggestion_changed", "a failed settle is only logged")
	eq(t, e.f.called("interrupt.settle"), 1, "the interruption is settled before the gates")
	eq(t, settles, 1, "the owed delivery is settled before the gates")

	_, err = e.accept("  ", "c2")
	eq(t, lcKind(err), ports.LcBad)
	eq(t, e.f.called("interrupt.settle")+settles, 2, "bad input is refused before anything is settled")
}

func breakSchema(t *testing.T, path, ddl string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(ddl)
	if err = errors.Join(err, raw.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptStopsBeforeAnyKeyWhenTheRetryLookupOrTheConversationCannotBeRead(t *testing.T) {
	t.Parallel()
	e := newSuggEnv(t, suggestion)
	breakSchema(t, e.path, "ALTER TABLE turns RENAME COLUMN client_request_id TO crid")
	_, err := e.accept(suggestion, "c1")
	eq(t, lcKind(err), ports.LcUpstream, "the retry lookup failed")
	eq(t, e.keys(), "", "no Tab without knowing whether this request already ran")

	g := newSuggEnv(t, suggestion)
	breakSchema(t, g.path, "ALTER TABLE conversations RENAME TO conversations_gone")
	_, err = g.accept(suggestion, "c1")
	eq(t, lcKind(err), ports.LcUpstream, "the conversation cannot be read")
	eq(t, g.keys(), "", "no Tab without a conversation")
}

func TestCleanupAnnotatesEveryErrorShape(t *testing.T) {
	t.Parallel()
	for _, kind := range []ports.LcErrorKind{ports.LcConflict, ports.LcUnprocessable, ports.LcUnavailable, ports.LcUncommitted} {
		in := &ports.LcError{Kind: kind, Body: map[string]any{"reason": "x"}}
		out := annotateCleanup(in, true)
		eq(t, out.Kind, kind)
		eq(t, out.Body["tab_sent"], any(true), kind)
		eq(t, out.Body["suggestion_restored"], any(true), kind)
		eq(t, out.Body["reason"], any("x"), kind)
		eq(t, annotateCleanup(in, false).Body["suggestion_restored"], any(false), kind)
		eq(t, len(in.Body), 1, "the original error is left as it was")
	}
	bare := annotateCleanup(&ports.LcError{Kind: ports.LcUnavailable}, false)
	eq(t, bare.Body["tab_sent"], any(true), "an error without a body still says Tab was pressed")
	up := annotateCleanup(lcUpstream("herdr down"), true)
	eq(t, up.Kind, ports.LcUpstream)
	eq(t, up.Message, "herdr down (tab_sent=true, suggestion_restored=true)")
	eq(t, annotateCleanup(lcUpstream("herdr down"), false).Message, "herdr down (tab_sent=true, suggestion_restored=false)")
	for _, kind := range []ports.LcErrorKind{ports.LcNotFound, ports.LcNotFoundValue, ports.LcBad, ports.LcBadValue, ports.LcForbidden} {
		in := &ports.LcError{Kind: kind, Message: "m"}
		eq(t, annotateCleanup(in, true), in, kind)
	}
}
