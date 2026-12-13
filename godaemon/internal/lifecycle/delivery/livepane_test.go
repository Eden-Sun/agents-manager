package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const liveRule = "─────────────────────────────────────────────"

type livePane struct {
	ops          int
	failAt       int
	failed       string
	wrote        bool
	kind         string
	transcript   []string
	composer     []string
	reads        int
	width        uint32
	rows         *uint32
	log          string
	swallowEnter bool
	swallowText  bool
	dropHeadOver int
	hideEcho     bool
	padEcho      bool
	suggestion   string
	enterRedraws []string
	afterEnter   []string
	overlay      string
	notice       string
	bound        bool
	notCurrent   bool
	readFail     func(n int) bool
	afterRead    func(lp *livePane, n int)
	afterTyped   func(lp *livePane)
	onKey        func(lp *livePane, key string) bool
	calls        []string
	texts        []string
	keys         []string
	prompts      []string
	inPaste      bool
	cursorRow    int
	cursorCol    int
}

func (lp *livePane) count(method string) int {
	n := 0
	for _, c := range lp.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (lp *livePane) render() string {
	if lp.overlay != "" {
		return lp.overlay
	}
	var b strings.Builder
	if lp.kind == "codex" {
		for _, l := range lp.transcript {
			b.WriteString(strings.Replace(l, "❯ ", "› ", 1) + "\n")
		}
		b.WriteString("\n")
		if len(lp.composer) == 0 {
			b.WriteString("›\n")
		} else {
			b.WriteString("› " + lp.composer[0] + "\n")
			for _, r := range lp.composer[1:] {
				b.WriteString("  " + r + "\n")
			}
		}
		b.WriteString("\ngpt-6-astra low · ~/proj · Context 3% used\n")
		return b.String()
	}
	for _, l := range lp.transcript {
		if lp.kind == "agy" {
			b.WriteString(strings.Replace(l, "❯ ", "> ", 1) + "\n")
			continue
		}
		b.WriteString(l)
		if lp.padEcho && strings.HasPrefix(l, "❯ ") {
			cols := int(lp.width)
			if cols == 0 {
				cols = 120
			}
			b.WriteString(strings.Repeat(" ", max(cols-len([]rune(l)), 0)))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "✻ Crunching… (%ds · esc to interrupt)\n", lp.reads)
	switch lp.kind {
	case "agy":
		rule := "────────────────────────────────────────"
		b.WriteString(" Antigravity CLI 1.2.16\n Gemini 3.1 Pro\n\n" + rule + "\n")
		if len(lp.composer) == 0 {
			b.WriteString(">\n")
		} else {
			b.WriteString("> " + lp.composer[0] + "\n")
		}
		b.WriteString(rule + "\n")
		return b.String()
	case "grok":
		b.WriteString("  ╭──────────────────────────────────────────╮\n")
		if len(lp.composer) == 0 {
			b.WriteString("  │ ❯                                        │\n")
		} else {
			fmt.Fprintf(&b, "  │ ❯ %-40s │\n", lp.composer[0])
			for _, r := range lp.composer[1:] {
				fmt.Fprintf(&b, "  │   %-40s │\n", r)
			}
		}
		b.WriteString("  ╰──────────────── Grok 4.6 (low) · always-approve ─╯\n")
		return b.String()
	}
	b.WriteString(liveRule + "\n")
	switch {
	case len(lp.composer) == 0 && lp.suggestion != "":
		b.WriteString("❯ \x1b[2m" + lp.suggestion + "\x1b[0m\n")
	case len(lp.composer) == 0:
		b.WriteString("❯\n")
	default:
		shown := lp.composer
		if lp.rows != nil {
			limit := max(ClaudeBoxMaxRows(*lp.rows), 1)
			shown = shown[max(len(shown)-limit, 0):]
		}
		for n, r := range shown {
			if n == 0 {
				b.WriteString("❯ " + r + "\n")
			} else {
				b.WriteString("  " + r + "\n")
			}
		}
	}
	b.WriteString(liveRule + "\n")
	if lp.notice != "" {
		b.WriteString("  " + lp.notice + "\n")
	}
	b.WriteString("  user. | proj | OP5 61% | 5h:53%(rst 2h 35m) | 7d:95%\n")
	return b.String()
}

func (lp *livePane) submit() {
	if lp.enterRedraws != nil {
		lp.composer = append([]string(nil), lp.enterRedraws...)
		return
	}
	rows := lp.composer
	lp.composer = nil
	lp.cursorRow = 0
	lp.cursorCol = 0
	if lp.log != "" && len(rows) > 0 {
		entry, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": strings.Join(rows, "\n")}})
		f, err := os.OpenFile(lp.log, os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.Write(append(entry, '\n'))
			_ = f.Close()
		}
	}
	if lp.afterEnter != nil {
		lp.composer, lp.afterEnter = lp.afterEnter, nil
	}
	if lp.hideEcho || len(rows) == 0 {
		return
	}
	lp.transcript = append(lp.transcript, "❯ "+rows[0])
	for _, r := range rows[1:] {
		lp.transcript = append(lp.transcript, "  "+r)
	}
}

func (lp *livePane) fault(name string) error {
	lp.ops++
	if lp.failAt > 0 && lp.ops == lp.failAt {
		lp.failed = name
		if name != "pane.read" && name != "sleep" {
			lp.wrote = true
		}
		return errors.New(name + " failed")
	}
	if lp.failed == "" && name != "pane.read" && name != "sleep" {
		lp.wrote = true
	}
	return nil
}

func (lp *livePane) ReadStyled(context.Context, string, string, uint32) (string, error) {
	if err := lp.fault("pane.read"); err != nil {
		return lp.render(), err
	}
	lp.reads++
	n := lp.reads
	if lp.readFail != nil && lp.readFail(n) {
		return lp.render(), errors.New("pane read failed")
	}
	lp.calls = append(lp.calls, "pane.read")
	screen := lp.render()
	if lp.afterRead != nil {
		lp.afterRead(lp, n)
	}
	return screen, nil
}

func (lp *livePane) PaneSize(context.Context, string) (uint32, bool, error) {
	return lp.width, lp.width != 0, nil
}

func (lp *livePane) AgentSessionBound(context.Context, string) bool { return lp.bound }

func (lp *livePane) typePiece(piece string) {
	for i := 0; i < len(piece); {
		rest := piece[i:]
		if strings.HasPrefix(rest, bracketedPasteOpen) {
			lp.inPaste = true
			i += len(bracketedPasteOpen)
			continue
		}
		if strings.HasPrefix(rest, bracketedPasteClose) {
			lp.inPaste = false
			i += len(bracketedPasteClose)
			continue
		}
		r, size := utf8.DecodeRuneInString(rest)
		if lp.kind == "agy" && !lp.inPaste && r == '≤' {
			lp.cursorRow = 0
			lp.cursorCol = 0
			i += size
			continue
		}
		if lp.kind == "agy" && !lp.inPaste && r == '≥' {
			if len(lp.composer) == 0 {
				lp.cursorRow = 0
				lp.cursorCol = 0
			} else {
				lp.cursorRow = len(lp.composer) - 1
				lp.cursorCol = len(lp.composer[lp.cursorRow])
			}
			i += size
			continue
		}
		if len(lp.composer) == 0 {
			lp.composer = []string{""}
			lp.cursorRow = 0
			lp.cursorCol = 0
		}
		if lp.cursorRow >= len(lp.composer) {
			lp.cursorRow = len(lp.composer) - 1
			lp.cursorCol = len(lp.composer[lp.cursorRow])
		}
		cur := lp.composer[lp.cursorRow]
		lp.cursorCol = min(max(lp.cursorCol, 0), len(cur))
		if r == '\n' {
			before := cur[:lp.cursorCol]
			after := cur[lp.cursorCol:]
			lp.composer[lp.cursorRow] = before
			lp.composer = append(lp.composer, "")
			copy(lp.composer[lp.cursorRow+2:], lp.composer[lp.cursorRow+1:])
			lp.composer[lp.cursorRow+1] = after
			lp.cursorRow++
			lp.cursorCol = 0
		} else {
			lp.composer[lp.cursorRow] = cur[:lp.cursorCol] + rest[:size] + cur[lp.cursorCol:]
			lp.cursorCol += size
		}
		i += size
	}
}

func (lp *livePane) SendText(_ context.Context, _, text string) error {
	if err := lp.fault("pane.send_text"); err != nil {
		return err
	}
	for _, piece := range herdr.SplitPaste(text, 1000) {
		lp.calls = append(lp.calls, "pane.send_text")
		lp.texts = append(lp.texts, piece)
		if lp.dropHeadOver > 0 && len(piece) > lp.dropHeadOver {
			cut := lp.dropHeadOver
			for cut < len(piece) && !isRuneStart(piece[cut]) {
				cut++
			}
			piece = piece[cut:]
		}
		if lp.swallowText {
			continue
		}
		lp.typePiece(piece)
	}
	if lp.afterTyped != nil {
		lp.afterTyped(lp)
	}
	return nil
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

func (lp *livePane) SendKeys(_ context.Context, _ string, keys []string) error {
	if err := lp.fault("pane.send_keys"); err != nil {
		return err
	}
	lp.calls = append(lp.calls, "pane.send_keys")
	prev := ""
	for _, k := range keys {
		k = strings.ToLower(k)
		lp.keys = append(lp.keys, k)
		if lp.onKey != nil && lp.onKey(lp, k) {
			prev = k
			continue
		}
		sendNow := k == "ctrl+s" && prev == "ctrl+x"
		switch {
		case (k == "enter" || sendNow) && !lp.swallowEnter:
			lp.submit()
		case k == "ctrl+c":
			lp.composer = nil
			lp.cursorRow = 0
			lp.cursorCol = 0
		case k == "ctrl+u" && len(lp.composer) > 0:
			lp.composer = lp.composer[:len(lp.composer)-1]
			if len(lp.composer) == 0 {
				lp.cursorRow = 0
				lp.cursorCol = 0
			} else {
				lp.cursorRow = len(lp.composer) - 1
				lp.cursorCol = len(lp.composer[lp.cursorRow])
			}
		}
		prev = k
	}
	return nil
}

func (lp *livePane) WaitForOutput(_ context.Context, _, _ string, lines uint32, needle string, _ time.Duration) (bool, error) {
	lp.calls = append(lp.calls, "pane.wait_for_output")
	rows := rustLines(lp.render())
	return needle != "" && strings.Contains(strings.Join(rows[max(len(rows)-int(lines), 0):], "\n"), needle), nil
}

func (lp *livePane) ViewportRows(context.Context, string) (*uint32, error) { return lp.rows, nil }

func (lp *livePane) Prompt(_ context.Context, _, text string, _ time.Duration) error {
	if err := lp.fault("agent.prompt"); err != nil {
		return err
	}
	lp.calls = append(lp.calls, "agent.prompt")
	lp.prompts = append(lp.prompts, text)
	return nil
}

func (lp *livePane) Current(context.Context) bool { return !lp.notCurrent }

func (lp *livePane) received(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(lp.log)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range rustLines(string(b)) {
		var v struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(l), &v) == nil {
			out = append(out, v.Message.Content)
		}
	}
	return out
}

type liveRig struct {
	s     Services
	lp    *livePane
	host  *fakeHost
	late  *fakeLate
	run   db.Run
	bot   db.Bot
	store *db.CoreStore
}

func wide(kind string) *livePane { return &livePane{kind: kind, width: 120} }

func newRig(t *testing.T, lp *livePane) *liveRig {
	t.Helper()
	kind := lp.kind
	if kind == "" {
		kind = "claude"
	}
	host := &fakeHost{pane: lp, typed: true, hostLocal: true, allowed: true}
	late := &fakeLate{}
	s := newPlanServices(host)
	s.Marker = fakeMarker{}
	s.Late = late
	s.Guard = fakeGuard("")
	return &liveRig{s: s, lp: lp, host: host, late: late, run: runWithPane(), bot: db.Bot{Kind: kind}}
}

func (r *liveRig) withTranscript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	store, _ := testdb.ShadowStore(t, fmt.Sprintf(`
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','issue-17','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, native_session_id, transcript_path, started_at) VALUES ('r1','b','running','idle','%%1','sess-1','%s','t');`, path))
	r.store, r.s.Store = store, store
	r.lp.log = path
	r.run.NativeSessionID, r.run.TranscriptPath = sp("sess-1"), &path
	r.bot.InjectHooks = 1
	return path
}

func (r *liveRig) deliver(t *testing.T, text string) Delivered {
	t.Helper()
	d, err := r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, text, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (r *liveRig) plan(t *testing.T, text string) Plan {
	t.Helper()
	plan, not := r.s.PlanDelivery(context.Background(), r.lp, r.run, r.bot, text, false, false)
	if not != nil {
		t.Fatalf("plan refused: %+v", *not)
	}
	return plan
}

func (r *liveRig) execute(t *testing.T, text string, plan Plan) Delivered {
	t.Helper()
	d, err := r.s.ExecuteDelivery(context.Background(), r.lp, r.run, r.bot, text, plan)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (r *liveRig) typeText(t *testing.T, text string, ready Ready) Typing {
	t.Helper()
	ty, err := r.s.TypeText(context.Background(), r.lp, r.run, r.bot, text, ready)
	if err != nil {
		t.Fatal(err)
	}
	return ty
}

func typed(proof ProofKind) Ready {
	return Ready{Kind: PlanType, Pane: "%1", Proof: Proof{Kind: proof}, Submit: SubmitEnter}
}

func not(reason string, retry bool) Delivered {
	return Delivered{Kind: NotAttempted, Reason: reason, Retry: retry}
}
