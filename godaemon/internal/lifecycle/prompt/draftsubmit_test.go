package prompt

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type draftPane struct {
	kind       string
	screen     string
	transcript []string
	composer   []string
	spinner    int
	keys       [][]string
	reads      int
	keyErr     error
	onEnter    func()
	suggestion string
	swallowTab bool
	readFail   func(n int) bool
	afterTab   func(p *draftPane)
}

func (p *draftPane) render() string {
	if p.screen != "" {
		return p.screen
	}
	var b strings.Builder
	if p.spinner > 0 {
		b.WriteString("✻ Crunching… (" + strings.Repeat("1", p.spinner) + "s · esc to interrupt)\n")
	}
	for _, r := range p.transcript {
		b.WriteString(r + "\n")
	}
	if p.kind == "grok" {
		b.WriteString("  ╭" + strings.Repeat("─", 40) + "╮\n")
		if len(p.composer) == 0 {
			b.WriteString("  │ ❯" + strings.Repeat(" ", 38) + "│\n")
		}
		for i, l := range p.composer {
			lead := "  │   "
			if i == 0 {
				lead = "  │ ❯ "
			}
			b.WriteString(lead + l + strings.Repeat(" ", max(0, 36-len([]rune(l)))) + "│\n")
		}
		b.WriteString("  ╰" + strings.Repeat("─", 40) + "╯\n\n  Enter:send  │  Shift+Enter/Opt+Enter:newline\n")
		return b.String()
	}
	b.WriteString("────────────────────\n")
	switch {
	case len(p.composer) == 0 && p.suggestion != "":
		b.WriteString("\x1b[38;5;8m❯\x1b[0m \x1b[2m" + p.suggestion + "\x1b[0m\n")
	case len(p.composer) == 0:
		b.WriteString("❯ \n")
	}
	for i, l := range p.composer {
		if i == 0 {
			b.WriteString("❯ " + l + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	b.WriteString("────────────────────\n  ? for shortcuts\n")
	return b.String()
}

func (p *draftPane) ReadSnapshot(_ context.Context, pane, source string, _ uint32) (composerdraft.Read, error) {
	p.reads++
	if p.readFail != nil && p.readFail(p.reads) {
		return composerdraft.Read{}, errors.New("pane gone")
	}
	text := p.render()
	if p.spinner > 0 {
		p.spinner++
	}
	return composerdraft.Read{PaneID: pane, Source: source, Format: "ansi", Text: text}, nil
}

func (p *draftPane) SendKeys(_ context.Context, _ string, keys []string) error {
	if p.keyErr != nil {
		return p.keyErr
	}
	p.keys = append(p.keys, keys)
	switch keys[0] {
	case "tab":
		if !p.swallowTab && p.suggestion != "" && len(p.composer) == 0 {
			p.composer = []string{p.suggestion}
			p.suggestion = ""
		}
		if p.afterTab != nil {
			p.afterTab(p)
		}
	case "ctrl+c":
		p.composer = nil
	case "Enter":
		if len(p.composer) > 0 {
			p.transcript = append(p.transcript, "❯ "+strings.Join(p.composer, " "))
		}
		p.composer = nil
		if p.onEnter != nil {
			p.onEnter()
		}
	}
	return nil
}

func (p *draftPane) PaneSize(context.Context, string) (uint32, bool, error) { return 0, false, nil }

func (p *draftPane) DraftPane(Client) composerdraft.Pane { return p }

type draftHost struct{}

func (draftHost) ProjectHostIsLocal(context.Context, string) (bool, error)    { return true, nil }
func (draftHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return true }
func (draftHost) CodexHome(context.Context, db.Bot) (string, bool)            { return "", false }

type draftDialogs struct{}

func (draftDialogs) AgentPromptReason(kind, plain string) (string, bool) {
	if kind == "codex" && delivery.ReviewOpen(plain) {
		return delivery.CodexHookReviewReason, true
	}
	return "", false
}

type writingOwed struct {
	*storeFakes
	p *Prompts
}

func (w writingOwed) Delivered(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	if err := w.storeFakes.Delivered(ctx, bot, turn, rec); err != nil {
		return err
	}
	return w.p.MarkDelivery(ctx, string(turn), rec, db.Now())
}

type memo struct{}

func (memo) RememberPaneTyped(ports.RunID) {}

type draftEnv struct {
	*orchEnv
	t    *testing.T
	pane *draftPane
	log  string
	s    *DraftSubmitter
}

func newDraftEnv(t *testing.T, kind string, transcript bool, composer ...string) *draftEnv {
	t.Helper()
	seed := "UPDATE runs SET pane_id='pane-d', pane_typed=1, native_session_id=NULL WHERE id='r'; UPDATE bots SET inject_hooks=0 WHERE id='b';"
	var log string
	if transcript {
		log = filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		seed += "UPDATE runs SET native_session_id='sess-d', transcript_path='" + log + "' WHERE id='r'; UPDATE bots SET inject_hooks=1 WHERE id='b';"
	}
	e := newOrchEnv(t, kind, seed)
	e.o.d.Owed = writingOwed{e.sf, e.o.d.Prompts}
	pane := &draftPane{kind: kind, composer: composer}
	e.client.onRead = func(int) { e.client.setScreen(pane.render()) }
	svc := composerdraft.Service{Store: e.store, Files: localfs.New(), Clock: &autoClock{}, Host: draftHost{}, Dialogs: draftDialogs{}}
	s, err := NewDraftSubmitter(e.o, DraftSubmitDeps{Draft: svc, Panes: pane, Memo: memo{}})
	if err != nil {
		t.Fatal(err)
	}
	return &draftEnv{orchEnv: e, t: t, pane: pane, log: log, s: s}
}

func (d *draftEnv) token() string {
	d.t.Helper()
	return composerdraft.DraftToken("r", "pane-d", strings.Join(d.pane.composer, "\n"))
}

func (d *draftEnv) submit(token, crid string) (ports.PromptOut, error) {
	return d.s.Submit(bg(), "b", token, crid)
}

func (d *draftEnv) race(point string, fn func()) {
	d.s.d.Draft.OnRace = func(p, _ string) {
		if p == point {
			fn()
		}
	}
}

func (d *draftEnv) userMessage() string {
	return scalarString(d.t, d.store, "SELECT content FROM messages WHERE conversation_id='c' AND role='user' ORDER BY created_at, rowid LIMIT 1")
}

func (d *draftEnv) writeLog(lines ...string) {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	if err := os.WriteFile(d.log, []byte(b.String()), 0o600); err != nil {
		d.t.Error(err)
	}
}

func (d *draftEnv) logOnEnter(lines ...string) {
	d.pane.onEnter = func() { d.writeLog(lines...) }
}

func (d *draftEnv) nothingPressed(msg string) {
	d.t.Helper()
	eq(d.t, len(d.pane.keys), 0, msg+": no key")
	eq(d.t, d.turns(d.t), int64(0), msg+": no turn")
}

func rawExec(t *testing.T, path, q string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func userEntry(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(b)
}

func TestSubmittingTheDraftPressesEnterAndOpensAProvenTurn(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "一段留在框裡的假草稿")
	d.logOnEnter(userEntry("一段留在框裡的假草稿"))
	token := d.token()
	out, err := d.submit(token, "s1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "ok")
	eq(t, len(d.client.texts), 0, "不重打字")
	eq(t, len(d.pane.keys) == 1 && d.pane.keys[0][0] == "Enter", true, "只按一次送出鍵")
	eq(t, len(d.pane.composer), 0)
	eq(t, d.turns(t), int64(1))
	eq(t, d.userMessage(), "一段留在框裡的假草稿")
	eq(t, scalarString(t, d.store, "SELECT delivery FROM turns WHERE id=?", out.TurnID), "ok")
	again, err := d.submit(token, "s1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID, out.TurnID)
	eq(t, len(d.pane.keys), 1)
}

func TestATokenFromAnotherRunAndPaneCannotSubmitThisDraft(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "same draft")
	foreign := composerdraft.DraftToken("other-run", "other-pane", "same draft")
	_, err := d.submit(foreign, "cross-run")
	eq(t, conflictReason(t, err), "draft_changed")
	d.nothingPressed("cross run")
}

func TestSubmittingADraftThatChangedOrIsGonePressesNothing(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "別人剛打的另一段")
	_, err := d.submit("一段留在框裡的假草稿", "s1")
	eq(t, conflictReason(t, err), "draft_changed")
	eq(t, lcBody(t, err)["draft"], any("別人剛打的另一段"))
	d.nothingPressed("changed")
	g := newDraftEnv(t, "claude", true)
	_, err = g.submit("一段留在框裡的假草稿", "s2")
	eq(t, conflictReason(t, err), "draft_gone")
	g.nothingPressed("gone")
}

func TestAnUnseenLongSuffixChangeBlocksSubmitEvenWhenThePrefixMatches(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("a", composerdraft.DraftShownChars)
	d := newDraftEnv(t, "claude", true, prefix+"suffix one")
	busy := NotAttemptedError("r", "composer_busy", true)
	observed := lcBody(t, d.s.d.Draft.WithDraft(bg(), d.pane, fetchRun(t, d.store, "r"), fetchBot(t, d.store, "b"), busy))
	eq(t, observed["draft"], any(prefix))
	old := observed["draft_token"].(string)
	eq(t, old, d.token())
	d.pane.composer = []string{prefix + "suffix two"}
	_, err := d.submit(old, "submit-long")
	eq(t, conflictReason(t, err), "draft_changed")
	eq(t, lcBody(t, err)["draft_token"] != any(old), true, "the changed suffix gets a different token")
	d.nothingPressed("suffix")
}

func TestSubmitRechecksTheComposerAfterCommitAndRetractsBeforeEnter(t *testing.T) {
	t.Parallel()
	for kind, transcript := range map[string]bool{"claude": true, "grok": false} {
		d := newDraftEnv(t, kind, transcript, "draft A")
		old := d.token()
		d.race("draft_before_enter", func() { d.pane.composer = []string{"draft B"} })
		_, err := d.submit(old, "stale-submit")
		eq(t, conflictReason(t, err), "draft_changed", kind)
		body := lcBody(t, err)
		eq(t, body["draft"], any("draft B"), kind)
		eq(t, body["draft_token"] != any(old), true, kind)
		eq(t, strings.Join(d.pane.composer, "|"), "draft B", kind)
		d.nothingPressed(kind + ": provisional A turn must be retracted")
		d.s.d.Draft.OnRace = nil
		if transcript {
			d.logOnEnter(userEntry("draft B"))
		}
		out, err := d.submit(body["draft_token"].(string), "confirmed-submit")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		eq(t, out.Delivery == "ok" || out.Delivery == "unverified", true, kind+" "+out.Delivery)
		eq(t, len(d.pane.keys) == 1 && d.pane.keys[0][0] == "Enter", true, kind+": only B gets Enter")
		eq(t, d.userMessage(), "draft B", kind)
		eq(t, d.turns(t), int64(1), kind)
	}
}

func TestSubmitRejectsAFramePositionChangeEvenWhenTheDraftTextMatches(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "grok", false, "draft A")
	token := d.token()
	d.race("draft_before_enter", func() { d.pane.transcript = append(d.pane.transcript, "composer moved one row") })
	_, err := d.submit(token, "revision-submit")
	eq(t, conflictReason(t, err), "draft_changed")
	body := lcBody(t, err)
	eq(t, body["draft"], any("draft A"))
	eq(t, body["draft_token"], any(token), "content identity is unchanged")
	eq(t, strings.Join(d.pane.composer, "|"), "draft A")
	d.nothingPressed("moved frame")
}

func TestSubmitRejectsASessionChangeBeforeEnter(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "draft A")
	token := d.token()
	d.race("draft_before_enter", func() {
		exec(t, d.store, "UPDATE runs SET native_session_id='replaced-session' WHERE bot_id='b' AND state='running'")
	})
	_, err := d.submit(token, "session-submit")
	eq(t, conflictReason(t, err), "draft_changed")
	eq(t, lcBody(t, err)["draft"], any("draft A"))
	eq(t, strings.Join(d.pane.composer, "|"), "draft A")
	d.nothingPressed("session changed")
}

func TestAnEnterHerdrRefusedWithdrawsTheTurn(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "一段留在框裡的假草稿")
	token := d.token()
	d.pane.keyErr = errors.New("pane.send_keys refused")
	_, err := d.submit(token, "s1")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, "Enter") {
		t.Fatalf("expected a 502 naming Enter, got %v", err)
	}
	eq(t, d.turns(t), int64(0))
	eq(t, strings.Join(d.pane.composer, "|"), "一段留在框裡的假草稿")
}

func TestAFailedExactTextCorrectionIsRetryableAndNeverReportsSuccess(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "screen text")
	token := d.token()
	exact := "transcript original text"
	d.logOnEnter(userEntry(exact))
	rawExec(t, d.path, `CREATE TRIGGER am_test_reject_draft_correction BEFORE UPDATE OF content ON messages
		WHEN NEW.content = 'transcript original text'
		BEGIN SELECT RAISE(ABORT, 'injected correction failure'); END`)
	_, err := d.submit(token, "correction-retry")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("failed correction write must not be a normal success: %v", err)
	}
	messageAdded := func() int {
		n := 0
		for _, ev := range d.sf.events {
			if ev.kind == "message_added" {
				n++
			}
		}
		return n
	}
	eq(t, messageAdded(), 0, "an uncorrected message is not published")
	eq(t, d.userMessage(), "screen text", "the failed write left the message alone")
	eq(t, scalarInt(t, d.store, "SELECT COUNT(*) FROM turns WHERE composer_draft_proof IS NOT NULL"), int64(1), "the checkpoint survives for the retry")
	rawExec(t, d.path, "DROP TRIGGER am_test_reject_draft_correction")
	retried, err := d.submit(token, "correction-retry")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, retried.Delivery, "ok")
	eq(t, d.userMessage(), exact)
	eq(t, scalarString(t, d.store, "SELECT prompt_text FROM turns WHERE id=?", retried.TurnID), exact)
	eq(t, scalarInt(t, d.store, "SELECT COUNT(*) FROM turns WHERE id=? AND composer_draft_proof IS NULL", retried.TurnID), int64(1), "checkpoint cleared")
	eq(t, d.turns(t), int64(1))
	eq(t, len(d.pane.keys), 1, "retry must not press Enter again")
}

func TestABlankTranscriptMessageLeavesTheCorrectionRetryable(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "claude", true, "screen text")
	token := d.token()
	d.logOnEnter(userEntry("   "))
	_, err := d.submit(token, "correction-retry")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("failed correction must not be a normal success: %v", err)
	}
	exact := "transcript original text"
	d.writeLog(userEntry(exact))
	retried, err := d.submit(token, "correction-retry")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, retried.Delivery, "ok")
	eq(t, d.userMessage(), exact)
	eq(t, scalarString(t, d.store, "SELECT prompt_text FROM turns WHERE id=?", retried.TurnID), exact)
	eq(t, d.turns(t), int64(1))
	eq(t, len(d.pane.keys), 1, "retry must not press Enter again")
}

func TestTwoNewUserMessagesNoneOursSubmitsOnceAndAnswersTheSameRequest(t *testing.T) {
	t.Parallel()
	draft := "畫面上讀到的草稿字"
	d := newDraftEnv(t, "claude", true, draft)
	token := d.token()
	d.logOnEnter(userEntry("別人一"), userEntry("別人二"))
	out, err := d.submit(token, "two-none")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "ok")
	eq(t, d.userMessage(), draft)
	eq(t, scalarInt(t, d.store, "SELECT COUNT(*) FROM turns WHERE id=? AND composer_draft_proof IS NULL", out.TurnID), int64(1))
	again, err := d.submit(token, "two-none")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID, out.TurnID)
}

func TestNr1936IdleAndWorkingTimersAllowStableSubmitButRejectDraftEdits(t *testing.T) {
	t.Parallel()
	for _, working := range []bool{false, true} {
		for _, changed := range []bool{false, true} {
			d := newDraftEnv(t, "grok", false, "draft A")
			d.pane.spinner = 1
			if working {
				exec(t, d.store, "UPDATE runs SET agent_status='working' WHERE id='r'")
			}
			token := d.token()
			if changed {
				d.race("draft_before_enter", func() { d.pane.composer = []string{"draft B"} })
			}
			out, err := d.submit(token, "timer-submit")
			if changed {
				eq(t, conflictReason(t, err), "draft_changed")
				d.nothingPressed("changed")
				eq(t, scalarInt(t, d.store, "SELECT COUNT(*) FROM messages"), int64(0))
				eq(t, strings.Join(d.pane.composer, "|"), "draft B")
				continue
			}
			if err != nil {
				t.Fatalf("working=%v: %v", working, err)
			}
			eq(t, out.Delivery, "unverified")
			eq(t, len(d.pane.keys) == 1 && d.pane.keys[0][0] == "Enter", true, "enter")
			eq(t, len(d.pane.composer), 0)
			eq(t, d.pane.reads >= 2, true, "reread")
		}
	}
}

func TestTheCodexHookReviewBoxIsNeverSubmittedAsADraft(t *testing.T) {
	t.Parallel()
	d := newDraftEnv(t, "codex", false)
	d.pane.screen = fixture(t, "codex-0.169.1-hooks-review.txt")
	stale := composerdraft.DraftToken("r", "pane-d", "1. Review hooks\n2. Trust all and continue\n3. Continue without trusting (hooks won't run)")
	_, err := d.submit(stale, "review-submit")
	eq(t, conflictReason(t, err), "dialog_open", "submit 要回 dialog_open")
	eq(t, len(d.client.texts)+d.client.keyCount(), 0, "一個鍵都不按")
	d.nothingPressed("review")
}

func TestSubmitGatesRefuseBeforeAnyRead(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		seed, reason string
	}{
		"in flight": {"INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','c','r','web','in_flight','ok','t');", "a turn is already in flight"},
		"blocked":   {"UPDATE runs SET agent_status='blocked' WHERE id='r';", "agent is blocked; answer the prompt first"},
		"stopping":  {"UPDATE runs SET state='stopping' WHERE id='r';", "run is not running"},
		"no run":    {"UPDATE runs SET state='exited', ended_at='t' WHERE id='r';", "bot has no active run"},
	} {
		d := newDraftEnv(t, "claude", false, "draft")
		exec(t, d.store, c.seed)
		_, err := d.submit(d.token(), "gated")
		eq(t, conflictReason(t, err), c.reason, name)
		eq(t, d.pane.reads, 0, name+": no read")
		eq(t, len(d.pane.keys), 0, name)
	}
	d := newDraftEnv(t, "claude", false, "draft")
	d.f.resumeWait = 3e9
	_, err := d.submit(d.token(), "resume")
	eq(t, conflictReason(t, err), "resume_unverified")
	eq(t, lcBody(t, err)["retry_after_s"], any(int64(3)))
	for _, blank := range [][2]string{{"", "crid"}, {"token", " "}} {
		_, err := d.submit(blank[0], blank[1])
		eq(t, lcKind(err), ports.LcBad, blank)
	}
}

func TestADraftSubmitterNeedsAClockAndAHost(t *testing.T) {
	e := newOrchEnv(t, "claude", "")
	full := composerdraft.Service{Store: e.store, Files: localfs.New(), Clock: &autoClock{}, Host: draftHost{}, Dialogs: draftDialogs{}}
	pane := &draftPane{kind: "claude"}
	if _, err := NewDraftSubmitter(e.o, DraftSubmitDeps{Draft: full, Panes: pane, Memo: memo{}}); err != nil {
		t.Fatal(err)
	}
	noClock, noHost := full, full
	noClock.Clock, noHost.Host = nil, nil
	for name, svc := range map[string]composerdraft.Service{"clock": noClock, "host": noHost} {
		if _, err := NewDraftSubmitter(e.o, DraftSubmitDeps{Draft: svc, Panes: pane, Memo: memo{}}); !errors.Is(err, ErrMissingDeps) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
