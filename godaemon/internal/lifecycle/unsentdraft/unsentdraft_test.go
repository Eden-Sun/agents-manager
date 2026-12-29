package unsentdraft

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const prompt = "請照 #1872 的裁示把 CI 的快取鍵改掉"

type fakePane struct {
	mu           sync.Mutex
	transcript   []string
	composer     []string
	overlay      string
	swallow      bool
	swallowClear bool
	failReads    int
	reads        int
	keys         [][]string
}

func (p *fakePane) render() string {
	if p.overlay != "" {
		return p.overlay
	}
	var b strings.Builder
	for _, l := range p.transcript {
		b.WriteString(strings.Replace(l, "❯ ", "› ", 1) + "\n")
	}
	b.WriteString("\n")
	if len(p.composer) == 0 {
		b.WriteString("›\n")
	} else {
		b.WriteString("› " + p.composer[0] + "\n")
		for _, r := range p.composer[1:] {
			b.WriteString("  " + r + "\n")
		}
	}
	b.WriteString("\ngpt-6-astra low · ~/proj · Context 3% used\n")
	return b.String()
}

func (p *fakePane) ReadComposer(_ context.Context, _ string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	if p.failReads > 0 {
		p.failReads--
		return "", errors.New("pane.read refused")
	}
	return p.render(), nil
}

func (p *fakePane) SendKeys(_ context.Context, _ string, keys []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append(p.keys, keys)
	if slices.Equal(keys, []string{"Enter"}) && !p.swallow && len(p.composer) > 0 {
		p.transcript = append(p.transcript, "❯ "+strings.Join(p.composer, "\n"))
		p.composer = nil
	}
	if slices.Equal(keys, []string{"ctrl+c"}) && !p.swallowClear {
		p.composer = nil
	}
	return nil
}

func (p *fakePane) Fence() ports.HostFence { return ports.HostFence{HostID: "local", Generation: 1} }

func (p *fakePane) enters() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, k := range p.keys {
		if slices.Equal(k, []string{"Enter"}) {
			n++
		}
	}
	return n
}

type fakeHost struct {
	pane     *fakePane
	observed []ports.RunID
	turns    []ports.TurnID
	added    []db.Message
}

func (h *fakeHost) ClientFor(context.Context, db.Run) (Client, error) { return h.pane, nil }

func (h *fakeHost) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}

func (h *fakeHost) DismissCodexCompletion(context.Context, Client, string, string, string, string) (bool, error) {
	return true, nil
}

func (h *fakeHost) ObserveWorking(run ports.RunID) { h.observed = append(h.observed, run) }

func (h *fakeHost) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.added = append(h.added, m)
}

func (h *fakeHost) EmitTurn(_ context.Context, t ports.TurnID) { h.turns = append(h.turns, t) }

func (h *fakeHost) Emit(context.Context, string, map[string]any) {}

type fixture struct {
	t     *testing.T
	ctx   context.Context
	store *db.CoreStore
	path  string
	pane  *fakePane
	host  *fakeHost
	c     *Checker
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','a-ci','codex','h','1');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('r','b','running','idle','ws-1','pane-b','agent','test','2026-09-16T00:00:00.000Z');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, auto_resend, prompt_text, created_at) VALUES ('t','c','r','web','in_flight','unknown',0,1,'` + prompt + `','2026-09-16T00:00:00.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES ('m','c','t','user','` + prompt + `','web',0,'2026-09-16T00:00:00.000Z');
`

func newFixture(t *testing.T, comp []string, swallow bool) *fixture {
	store, path := testdb.ShadowStore(t, seed)
	f := &fixture{t: t, ctx: context.Background(), store: store, path: path, pane: &fakePane{composer: comp, swallow: swallow}}
	f.host = &fakeHost{pane: f.pane}
	f.c = New(Deps{DB: store, Host: f.host, Echo: func(ctx context.Context, turn ports.TurnID) ([]string, error) {
		var out []string
		err := store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT content FROM messages WHERE turn_id=? AND role='user'", turn)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return err
				}
				out = append(out, s)
			}
			return rows.Err()
		})
		return out, err
	}})
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(f.ctx, func(c db.CoreConn) error {
		_, err := c.ExecContext(f.ctx, q, args...)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run() db.Run {
	f.t.Helper()
	var r *db.Run
	if err := f.store.Read(func(q db.CoreConn) (err error) { r, err = db.Fetch[db.Run](f.ctx, q, "r"); return err }); err != nil || r == nil {
		f.t.Fatal(err)
	}
	return *r
}

func (f *fixture) turn() db.Turn {
	f.t.Helper()
	var r *db.Turn
	if err := f.store.Read(func(q db.CoreConn) (err error) { r, err = db.Fetch[db.Turn](f.ctx, q, "t"); return err }); err != nil || r == nil {
		f.t.Fatal(err)
	}
	return *r
}

func (f *fixture) strs(query string, args ...any) []string {
	f.t.Helper()
	var out []string
	if err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(f.ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) resends() string { return f.strs("SELECT resend_count FROM turns WHERE id='t'")[0] }

func (f *fixture) alerts() []string {
	return f.strs("SELECT event_key FROM supervisor_inbox WHERE kind='ops_alert' ORDER BY rowid")
}

func (f *fixture) check() stuckturns.Recovery {
	f.t.Helper()
	rec, err := f.c.BeforeIdleClose(f.ctx, f.run(), f.turn())
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

func want[T comparable](t *testing.T, got, w T, msg string) {
	t.Helper()
	if got != w {
		t.Fatalf("%s: got %v want %v", msg, got, w)
	}
}

func TestTheShapeLogCarriesStructureAndNeverTheScreenText(t *testing.T) {
	screen := "› [Pasted Content 1913 chars]\n\ngpt-6-astra secret-model\n"
	shape := boxShape("codex", screen, strings.Repeat("字", 7), composer.BoxNonEmpty)
	for _, s := range []string{"folded_chars=1913", "sent_chars=7", "glyph_row=0", "from_bottom=3", "glyph_in_tail=true"} {
		if !strings.Contains(shape, s) {
			t.Fatalf("%s: %s", s, shape)
		}
	}
	if strings.Contains(shape, "Pasted") || strings.Contains(shape, "secret") {
		t.Fatalf("不得含畫面文字：%s", shape)
	}
	if !strings.Contains(boxShape("codex", "\x1b[36m›\x1b[0m dispatch\n\nfooter\n", "dispatch", composer.BoxNonEmpty), "glyph_row=0") {
		t.Fatal("styled glyph")
	}
	if n := utf8.RuneCountInString(boxShape("codex", strings.Repeat("x\n", 5000), "", composer.BoxUnready)); n > diagnoseMaxChars {
		t.Fatalf("len %d", n)
	}
}

func TestAPromptLeftInTheComposerGetsOneEnterInsteadOfAFallbackClose(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	want(t, f.check(), stuckturns.Wait, "補按 Enter 的這一輪不收")
	want(t, f.pane.enters(), 1, "enters")
	want(t, f.turn().Status, "in_flight", "status")
	want(t, f.resends(), "1", "額度用掉、寫在 DB")
	want(t, len(f.pane.composer), 0, "Enter 把字送出去了")
	want(t, len(f.alerts()), 0, "alerts")
	if !slices.Equal(f.host.observed, []ports.RunID{"r"}) {
		t.Fatalf("observe working: %v", f.host.observed)
	}
}

func TestAPromptStillInTheComposerAfterTheOneEnterFailsWithAnAlert(t *testing.T) {
	f := newFixture(t, []string{prompt}, true)
	want(t, f.check(), stuckturns.Wait, "first")
	want(t, f.pane.enters(), 1, "enters")
	want(t, f.check(), stuckturns.Failed, "second")
	tr := f.turn()
	want(t, tr.Status, "failed", "不是 completed_fallback")
	want(t, tr.Delivery, "unknown", "送達欄位不動")
	want(t, f.pane.enters(), 1, "不按第二次")
	if !slices.Equal(f.pane.composer, []string{prompt}) {
		t.Fatal("不清框")
	}
	for _, k := range f.pane.keys {
		if !slices.Equal(k, []string{"Enter"}) {
			t.Fatalf("沒有 ctrl+c 之類的清框鍵: %v", k)
		}
	}
	if got := f.alerts(); !slices.Equal(got, []string{"undelivered_draft:t"}) {
		t.Fatalf("%v", got)
	}
	want(t, f.strs("SELECT COUNT(*) FROM messages WHERE turn_id='t' AND role='system' AND content LIKE '%Enter 沒有生效%'")[0], "1", "note")
}

func TestASpentResendBudgetIsNotPressedAgainAfterARestart(t *testing.T) {
	f := newFixture(t, []string{prompt}, true)
	f.exec("UPDATE turns SET resend_count=1 WHERE id='t'")
	want(t, f.check(), stuckturns.Failed, "failed")
	want(t, f.pane.enters(), 0, "enters")
	want(t, f.turn().Status, "failed", "status")
	if got := f.alerts(); !slices.Equal(got, []string{"undelivered_draft:t"}) {
		t.Fatalf("%v", got)
	}
}

func TestAnEmptyComposerDoesNotProveSubmission(t *testing.T) {
	f := newFixture(t, nil, false)
	want(t, f.check(), stuckturns.Proceed, "交回 stuckturns 收尾")
	want(t, f.pane.enters(), 0, "enters")
	want(t, len(f.alerts()), 0, "alerts")
}

func TestAnEditedDraftIsNeverSubmittedAndRaisesOneSuspectAlert(t *testing.T) {
	f := newFixture(t, []string{"請照 #1872 的裁示把 CI 的快取鍵改成別的名字"}, false)
	want(t, f.check(), stuckturns.Proceed, "proceed")
	want(t, f.pane.enters(), 0, "不是我們那一則就不按")
	if got := f.alerts(); !slices.Equal(got, []string{"undelivered_draft_suspect:t"}) {
		t.Fatalf("%v", got)
	}
	want(t, f.check(), stuckturns.Proceed, "again")
	if got := f.alerts(); !slices.Equal(got, []string{"undelivered_draft_suspect:t"}) {
		t.Fatalf("同一個 key 只寫一次: %v", got)
	}
	want(t, f.pane.enters(), 0, "enters")
}

func TestARunThatChangedBeforeTheKeyIsNotPressed(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	run, tr := f.run(), f.turn()
	f.exec("UPDATE runs SET pane_id='pane-moved' WHERE id='r'")
	rec, err := f.c.BeforeIdleClose(f.ctx, run, tr)
	if err != nil {
		t.Fatal(err)
	}
	want(t, rec, stuckturns.Wait, "wait")
	want(t, f.pane.enters(), 0, "pane 換了就不按")
	want(t, f.resends(), "0", "沒按就退還額度")
	want(t, f.turn().Status, "in_flight", "status")
}

func TestAComposerEditedAfterTheFirstReadIsNotPressed(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	run, tr := f.run(), f.turn()
	if ok, err := f.c.claimResend(f.ctx, "t"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	f.pane.composer = []string{"請照 #1872 的裁示把 CI 的快取鍵改成別的名字"}
	rec, err := f.c.PressEnterOnce(f.ctx, run, "codex", tr, []string{prompt})
	if err != nil {
		t.Fatal(err)
	}
	want(t, rec, stuckturns.Wait, "wait")
	want(t, f.pane.enters(), 0, "框裡的字已經不是這一則就不按")
	want(t, f.resends(), "0", "沒按就退還額度")
	want(t, f.turn().Status, "in_flight", "status")
}

func TestAnUnreadableScreenInsideTheFenceRefundsTheResendWithoutPressing(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	run, tr := f.run(), f.turn()
	if ok, err := f.c.claimResend(f.ctx, "t"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	want(t, f.resends(), "1", "claimed")
	f.pane.failReads = 1
	rec, err := f.c.PressEnterOnce(f.ctx, run, "codex", tr, []string{prompt})
	if err != nil {
		t.Fatal(err)
	}
	want(t, rec, stuckturns.Wait, "wait")
	want(t, f.pane.enters(), 0, "讀不到畫面就不按")
	want(t, f.resends(), "0", "鍵沒送就退還額度")
	want(t, f.turn().Status, "in_flight", "status")
}

func TestAFullUnreadableTableEvictsTheOldestSoANewTurnStillWaits(t *testing.T) {
	u := unreadable{rounds: map[string]roundEntry{}}
	for i := range 4 {
		if !u.again(fmt.Sprintf("stale-%d", i), 4) {
			t.Fatal("stale should wait")
		}
	}
	want(t, len(u.rounds), 4, "len")
	for round := uint32(1); round <= UnreadableRounds; round++ {
		want(t, u.again("fresh", 4), round < UnreadableRounds, fmt.Sprintf("第 %d 輪", round))
	}
	if _, ok := u.rounds["stale-0"]; ok {
		t.Fatal("最舊的先被淘汰")
	}
	if _, ok := u.rounds["stale-3"]; !ok {
		t.Fatal("其餘不動")
	}
	if len(u.rounds) > 4 {
		t.Fatal("len")
	}
}

func TestAnUnreadableScreenWaitsThreeSweepsThenClosesAsBefore(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	for round := 0; round < UnreadableRounds; round++ {
		f.pane.failReads = 1
		rec := f.check()
		if round+1 < UnreadableRounds {
			want(t, rec, stuckturns.Wait, fmt.Sprintf("第 %d 輪讀不到：不收", round+1))
			want(t, f.turn().Status, "in_flight", "status")
		} else {
			want(t, rec, stuckturns.Proceed, "第三輪還讀不到：照原本收尾")
		}
	}
	want(t, f.pane.enters(), 0, "enters")
	want(t, len(f.alerts()), 0, "alerts")
}

func TestAVerifiedTurnIsClosedAsBeforeWithoutReadingTheScreen(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	f.exec("UPDATE turns SET delivery_verified=1 WHERE id='t'")
	want(t, f.check(), stuckturns.Proceed, "proceed")
	want(t, f.pane.reads, 0, "連畫面都不讀")
	want(t, f.pane.enters(), 0, "enters")
}

func TestAnUnreadableComposerWaitsForItsRoundsThenAlertsOnce(t *testing.T) {
	var filler []string
	for i := 1; i <= 450; i++ {
		filler = append(filler, fmt.Sprintf("filler %d", i))
	}
	f := newFixture(t, filler, false)
	want(t, f.check(), stuckturns.Wait, "1")
	want(t, f.check(), stuckturns.Wait, "2")
	want(t, len(f.alerts()), 0, "還在等輪數")
	want(t, f.check(), stuckturns.Proceed, "3")
	key := "undelivered_draft_unreadable:t"
	if got := f.alerts(); !slices.Equal(got, []string{key}) {
		t.Fatalf("%v", got)
	}
	want(t, f.pane.enters(), 0, "讀不到就不按任何鍵")
	payload := f.strs("SELECT payload_json FROM supervisor_inbox WHERE event_key=?", key)[0]
	if !strings.Contains(payload, "pane-b") {
		t.Fatal("告警帶 pane")
	}
	if strings.Contains(payload, "filler") {
		t.Fatal("告警不含畫面內容")
	}
	for range UnreadableRounds {
		f.check()
	}
	if got := f.alerts(); !slices.Equal(got, []string{key}) {
		t.Fatalf("同一個 episode 只發一次: %v", got)
	}
}

func TestALongCodexDispatchIsRecoveredWithOneDurableEnter(t *testing.T) {
	var rows []string
	for i := range 96 {
		if i == 31 {
			rows = append(rows, "")
		} else {
			rows = append(rows, fmt.Sprintf("dispatch step %d: preserve exact contents", i))
		}
	}
	text := strings.Join(rows, "\n")
	f := newFixture(t, rows, false)
	f.exec("UPDATE turns SET prompt_text=? WHERE id='t'", text)
	f.exec("UPDATE messages SET content=? WHERE turn_id='t' AND role='user'", text)
	want(t, f.check(), stuckturns.Wait, "wait")
	want(t, f.pane.enters(), 1, "enters")
	want(t, f.resends(), "1", "resends")
	want(t, len(f.pane.composer), 0, "composer")
	want(t, f.turn().Status, "in_flight", "status")
}

func TestAClaudeDraftTallerThanTheScreenGetsOneEnterAndNoMore(t *testing.T) {
	var text strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&text, "逐字稿第 %d 行：與會者討論專案進度與下週分工，記錄原文不作摘要。\n", i)
	}
	body := strings.TrimRight(text.String(), "\n")
	all := strings.Split(body, "\n")
	var screen strings.Builder
	for _, l := range all[len(all)-40:] {
		screen.WriteString("  " + l + "\n")
	}
	screen.WriteString(strings.Repeat("─", 45) + "\n")
	screen.WriteString("  user. | web | 5h:53% | 7d:95%\n")
	f := newFixture(t, nil, true)
	f.exec("UPDATE bots SET kind='claude' WHERE id='b'")
	f.exec("UPDATE turns SET prompt_text=? WHERE id='t'", body)
	f.exec("UPDATE messages SET content=? WHERE turn_id='t' AND role='user'", body)
	f.pane.overlay = screen.String()
	want(t, composer.BoxStateFor("claude", f.pane.overlay), composer.BoxUnready, "the plain reader cannot see the box")
	want(t, f.check(), stuckturns.Wait, "first sweep presses once")
	want(t, f.pane.enters(), 1, "one Enter")
	want(t, f.resends(), "1", "budget spent in the DB")
	want(t, f.check(), stuckturns.Failed, "second sweep does not press again")
	want(t, f.pane.enters(), 1, "still one Enter")
	want(t, f.turn().Status, "failed", "status")
}
