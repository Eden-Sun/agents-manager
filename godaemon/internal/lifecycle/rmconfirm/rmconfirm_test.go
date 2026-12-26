package rmconfirm

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/surveydismiss"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`

type pane struct {
	screens  []string
	keys     [][]string
	reads    int
	fail     bool
	sendFail bool
}

func (p *pane) PaneRead(_ context.Context, id, source string, _ uint32) (herdr.PaneRead, error) {
	if p.fail {
		return herdr.PaneRead{}, errors.New("unreachable")
	}
	text := p.screens[min(p.reads, len(p.screens)-1)]
	p.reads++
	return herdr.PaneRead{PaneID: id, Source: source, Text: text}, nil
}

func (p *pane) PaneSendKeys(_ context.Context, _ string, keys []string) error {
	if p.sendFail {
		return errors.New("send failed")
	}
	p.keys = append(p.keys, keys)
	return nil
}

func (p *pane) SocketPath() string { return "sock" }

func (p *pane) show(screens ...string) { p.screens, p.reads = screens, 0 }

func (p *pane) SessionForRun(context.Context, db.Run) (string, bool) { return "s", true }

func (p *pane) ClientForSession(context.Context, string, string) (surveydismiss.Client, bool) {
	return p, true
}

type rig struct {
	p          *Presser
	pane       *pane
	run        db.Run
	raw        *sql.DB
	on, locked bool
	announced  bool
	phone      bool
	now        time.Time
}

func newRig(t *testing.T, kind string) *rig {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	g := &rig{pane: &pane{}, raw: raw, on: true}
	for _, q := range []string{
		"INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','" + kind + "','h','t')",
		"INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('r','b','running','blocked','ws','pane','a','s','t')",
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := store.Read(func(q db.CoreConn) error {
		run, err := db.Fetch[db.Run](context.Background(), q, "r")
		if err == nil {
			g.run = *run
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	g.p, err = New(Deps{
		Store: store, Routes: g.pane,
		Enabled:    func() bool { return g.on },
		TryBotLock: func(string) (func(), bool) { return func() {}, !g.locked },
		Announced:  func(string) bool { return g.announced },
		OnPhone:    func(bot string) bool { return g.phone && bot == "b" },
		Now:        func() time.Time { return g.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *rig) observe(times int) {
	for range times {
		g.p.Observe(context.Background(), g.run)
	}
}

func dialog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.337-dangerous-rm.txt")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "rm -rf $(echo /tmp/zz-none)/*", "rm -rf /tmp/claude-1000/x/a.png")
}

func dangerLine(t *testing.T) string {
	t.Helper()
	for line := range strings.Lines(dialog(t)) {
		if strings.Contains(line, "Dangerous rm operation") {
			return line
		}
	}
	t.Fatal("no warning on the screen")
	return ""
}

const shown = "rm -rf /tmp/claude-1000/x/a.png"

func with(t *testing.T, old, new string) string {
	t.Helper()
	out := strings.ReplaceAll(dialog(t), old, new)
	if out == dialog(t) {
		t.Fatalf("%q is not on the screen", old)
	}
	return out
}

func captured(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.358-" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const idle = "⏺ done\n────────────────────\n❯\n────────────────────\n"

var enter = [][]string{{"Enter"}}

func TestEnterOnceForEachDialog(t *testing.T) {
	g := newRig(t, "claude")
	g.pane.show(dialog(t))
	g.observe(3)
	if !reflect.DeepEqual(g.pane.keys, enter) {
		t.Fatalf("one dialog: %v", g.pane.keys)
	}
	g.pane.show(with(t, "a.png", "b.png"))
	g.observe(2)
	if len(g.pane.keys) != 2 {
		t.Fatalf("another command in the same run gets its own press: %v", g.pane.keys)
	}
	g.pane.show(idle)
	g.observe(1)
	g.pane.show(with(t, "a.png", "b.png"))
	g.observe(1)
	if len(g.pane.keys) != 3 {
		t.Fatalf("the same command asked again after the dialog went away gets one more press: %v", g.pane.keys)
	}
}

func TestAnUnreadablePaneDoesNotCountAsTheDialogGone(t *testing.T) {
	g := newRig(t, "claude")
	g.pane.show(dialog(t))
	g.observe(1)
	g.pane.fail = true
	g.observe(1)
	g.pane.fail = false
	g.observe(1)
	if len(g.pane.keys) != 1 {
		t.Fatalf("keys = %v", g.pane.keys)
	}
}

func TestPressesNothing(t *testing.T) {
	onNo := func(t *testing.T) string { return with(t, " ❯ 1. Yes\n   2. No\n", "   1. Yes\n ❯ 2. No\n") }
	risky := func(t *testing.T) string { return with(t, "/tmp/claude-1000/x/a.png", "/tmp/$X/*") }
	for name, set := range map[string]func(t *testing.T, g *rig){
		"setting off":  func(t *testing.T, g *rig) { g.on = false; g.pane.show(dialog(t)) },
		"cursor on No": func(t *testing.T, g *rig) { g.pane.show(onNo(t)) },
		"three options": func(t *testing.T, g *rig) {
			g.pane.show(with(t, "   2. No\n", "   2. No\n   3. No, and tell Claude what to do\n"))
		},
		"refused target":   func(t *testing.T, g *rig) { g.pane.show(risky(t)) },
		"zsh array target": func(t *testing.T, g *rig) { g.pane.show(with(t, "/tmp/claude-1000/x/a.png", "/tmp/a/$path")) },
		"fixture target": func(t *testing.T, g *rig) {
			g.pane.show(with(t, "/tmp/claude-1000/x/a.png", "$(echo /tmp/zz-none)/*"))
		},
		"wrapped command":                      func(t *testing.T, g *rig) { g.pane.show(with(t, "/x/a.png\n╌", "/x/a.png\n /tmp/$Y/*\n╌")) },
		"cursor moved before the press":        func(t *testing.T, g *rig) { g.pane.show(dialog(t), onNo(t)) },
		"command changed before the press":     func(t *testing.T, g *rig) { g.pane.show(dialog(t), with(t, "a.png", "b.png")) },
		"target turned risky before the press": func(t *testing.T, g *rig) { g.pane.show(dialog(t), risky(t)) },
		"dialog gone before the press":         func(t *testing.T, g *rig) { g.pane.show(dialog(t), idle) },
		"claude could not read the command": func(t *testing.T, g *rig) {
			g.pane.show(with(t, dangerLine(t), " │ Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous removal.\n"))
		},
		"the shell may read it differently": func(t *testing.T, g *rig) {
			g.pane.show(with(t, dangerLine(t), " │ Dangerous rm operation not ruled out — the shell may read this command differently than it was parsed\n"))
		},
		"the check took too long": func(t *testing.T, g *rig) {
			g.pane.show(with(t, dangerLine(t), " │ Dangerous rm operation not ruled out — checking the command took too long\n"))
		},
		"rmdir": func(t *testing.T, g *rig) {
			g.pane.show(with(t, dangerLine(t), " Dangerous rmdir operation on critical path: /\n"))
		},
		"shell script claude could not check": func(t *testing.T, g *rig) {
			g.pane.show(with(t, dangerLine(t), " This shell -c script runs rm and could not be checked\n"))
		},
		"permission rule denies a command": func(t *testing.T, g *rig) {
			g.pane.show(with(t, dangerLine(t), " A permission rule denies a command in this shell -c script\n"))
		},
		"real rmdir box":        func(t *testing.T, g *rig) { g.pane.show(captured(t, "rmdir")) },
		"real shell script box": func(t *testing.T, g *rig) { g.pane.show(captured(t, "shell-c-unchecked")) },
		"real permission box":   func(t *testing.T, g *rig) { g.pane.show(captured(t, "shell-c-denied")) },
		"bot busy elsewhere":    func(t *testing.T, g *rig) { g.locked = true; g.pane.show(dialog(t)) },
		"run no longer running": func(t *testing.T, g *rig) {
			g.pane.show(dialog(t))
			if _, err := g.raw.Exec("UPDATE runs SET state='stopping' WHERE id='r'"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		g := newRig(t, "claude")
		set(t, g)
		g.observe(1)
		if len(g.pane.keys) != 0 {
			t.Errorf("%s: pressed %v", name, g.pane.keys)
		}
	}
	for _, kind := range []string{"codex", "muse-claude"} {
		g := newRig(t, kind)
		g.pane.show(dialog(t))
		g.observe(1)
		if len(g.pane.keys) != 0 {
			t.Errorf("%s: pressed %v", kind, g.pane.keys)
		}
	}
}

func TestOnlyADialogJustAnsweredCountsAsHandled(t *testing.T) {
	g := newRig(t, "claude")
	g.pane.show(dialog(t))
	if g.p.Handled("r", shown) {
		t.Fatal("nothing was pressed yet")
	}
	g.observe(1)
	if !g.p.Handled("r", shown) || g.p.Handled("r", "rm -rf /tmp/claude-1000/x/b.png") || g.p.Handled("other", shown) {
		t.Fatal("handled is this run and this command only")
	}
	g.observe(1)
	if g.p.Handled("r", shown) || len(g.pane.keys) != 1 {
		t.Fatalf("still on screen at the next observation: back to the manual flow, no second press: %v", g.pane.keys)
	}
	for name, set := range map[string]func(g *rig){
		"send failed":    func(g *rig) { g.pane.sendFail = true },
		"bot busy":       func(g *rig) { g.locked = true },
		"setting off":    func(g *rig) { g.on = false },
		"unreadable":     func(g *rig) { g.pane.fail = true },
		"not claude":     nil,
		"cursor on No":   func(g *rig) { g.pane.show(with(t, " ❯ 1. Yes\n   2. No\n", "   1. Yes\n ❯ 2. No\n")) },
		"refused target": func(g *rig) { g.pane.show(with(t, "/tmp/claude-1000/x/a.png", "/tmp/$X/*")) },
	} {
		kind := "claude"
		if set == nil {
			kind = "muse-claude"
		}
		g := newRig(t, kind)
		g.pane.show(dialog(t))
		if set != nil {
			set(g)
		}
		g.observe(1)
		for _, command := range []string{shown, "rm -rf /tmp/$X/*"} {
			if g.p.Handled("r", command) {
				t.Errorf("%s: %q counts as handled without a press", name, command)
			}
		}
	}
	g = newRig(t, "claude")
	g.pane.sendFail = true
	g.pane.show(dialog(t))
	g.observe(1)
	g.pane.sendFail = false
	g.observe(1)
	if len(g.pane.keys) != 1 || !g.p.Handled("r", shown) {
		t.Fatalf("a failed send is retried: %v", g.pane.keys)
	}
}

func TestSuppressionEndsWhenThePresserCanNoLongerVouchForTheDialog(t *testing.T) {
	for name, after := range map[string]func(g *rig){
		"read fails":         func(g *rig) { g.pane.fail = true; g.observe(1) },
		"window passed":      func(g *rig) { g.now = g.now.Add(handledFor + time.Second) },
		"setting turned off": func(g *rig) { g.on = false; g.observe(1) },
		"run stopped": func(g *rig) {
			if _, err := g.raw.Exec("UPDATE runs SET state='stopping' WHERE id='r'"); err != nil {
				t.Fatal(err)
			}
			g.observe(1)
		},
	} {
		g := newRig(t, "claude")
		g.pane.show(dialog(t))
		g.observe(1)
		if !g.p.Handled("r", shown) {
			t.Fatalf("%s: pressed, so handled right after", name)
		}
		g.now = g.now.Add(handledFor)
		if !g.p.Handled("r", shown) {
			t.Fatalf("%s: still inside the window", name)
		}
		g.now = g.now.Add(-handledFor)
		after(g)
		if g.p.Handled("r", shown) || len(g.pane.keys) != 1 {
			t.Errorf("%s: still handled, keys %v", name, g.pane.keys)
		}
	}
}

func TestADialogDuringAPhoneCallIsLeftToTheUser(t *testing.T) {
	g := newRig(t, "claude")
	g.phone = true
	g.pane.show(dialog(t))
	g.observe(3)
	if len(g.pane.keys) != 0 || g.p.Handled("r", shown) {
		t.Fatalf("a spoken request was approved by the daemon: %v", g.pane.keys)
	}
}

func TestAnAnnouncedDialogIsLeftToTheUser(t *testing.T) {
	g := newRig(t, "claude")
	g.announced = true
	g.pane.show(dialog(t))
	g.observe(2)
	if len(g.pane.keys) != 0 || g.p.Handled("r", shown) {
		t.Fatalf("pressed after the notice: %v", g.pane.keys)
	}
	g.announced = false
	g.locked = true
	g.observe(1)
	g.locked, g.announced = false, true
	g.observe(1)
	if len(g.pane.keys) != 0 {
		t.Fatalf("lock busy first, announced meanwhile: %v", g.pane.keys)
	}
}

func TestTextBelowTheDialogMeansItIsNotTheLiveDialog(t *testing.T) {
	rule := strings.Repeat("─", 96)
	for name, below := range map[string]string{
		"composer with a draft": rule + "\n❯ please also delete the logs\n" + rule + "\n",
		"empty composer":        rule + "\n❯ \n" + rule + "\n",
		"spinner":               "✻ Cogitating… (12s · esc to interrupt)\n",
		"another dialog":        " Approve subagent plan?\n ❯ Yes, and switch to default\n   No\n Use arrow keys to navigate · Enter to select\n",
		"agent output":          "⏺ I quoted the dialog above.\n",
		"status line":           "  main | bot | Opus 5 31%\n",
		"another footer":        " Esc to cancel · Tab to amend\n",
	} {
		g := newRig(t, "claude")
		g.pane.show(dialog(t) + "\n" + below)
		g.observe(1)
		if len(g.pane.keys) != 0 {
			t.Errorf("%s: pressed %v", name, g.pane.keys)
		}
	}
	g := newRig(t, "claude")
	g.pane.show(with(t, " Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt\n", ""))
	g.observe(1)
	if len(g.pane.keys) != 0 {
		t.Errorf("no footer row: pressed %v", g.pane.keys)
	}
	g = newRig(t, "claude")
	g.pane.show(with(t, " Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt\n", " Esc to cancel\n"))
	g.observe(1)
	if len(g.pane.keys) != 0 {
		t.Errorf("a shorter footer is not the dialog's own: pressed %v", g.pane.keys)
	}
}

func TestVariablesTheCommandProvesNonEmptyAreApproved(t *testing.T) {
	for _, command := range []string{`rm -f "${D:?}"/*.png`, `D=/tmp/claude-1000/x; rm -rf "$D"/*`} {
		g := newRig(t, "claude")
		g.pane.show(with(t, "rm -rf /tmp/claude-1000/x/a.png", command))
		g.observe(2)
		if !reflect.DeepEqual(g.pane.keys, enter) {
			t.Errorf("%s: %v", command, g.pane.keys)
		}
	}
}

func dialog358(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.358-dangerous-rm.txt")
	if err != nil {
		t.Fatal(err)
	}
	const captured = "rm -rf $(echo /tmp/claude-1000/s/879570080358/scratchpad/rmcap/work/zz-none)/*"
	out := strings.ReplaceAll(string(b), captured, shown)
	if out == string(b) {
		t.Fatal("the captured command is not on the 2.1.358 fixture")
	}
	return out
}

func TestTheLowercaseFooterOf2341IsPressedOnlyWhenWhole(t *testing.T) {
	const footer = "tab to amend · ctrl+x r to report unwanted prompt · esc to cancel"
	g := newRig(t, "claude")
	g.pane.show(dialog358(t))
	g.observe(2)
	if !reflect.DeepEqual(g.pane.keys, enter) {
		t.Fatalf("2.1.358 dialog: %v", g.pane.keys)
	}
	rule := strings.Repeat("─", 96)
	for name, screen := range map[string]string{
		"captured command":  strings.ReplaceAll(dialog358(t), shown, "rm -rf $(echo /tmp/zz-none)/*"),
		"extra segment":     strings.Replace(dialog358(t), footer, footer+" · shift+tab to cycle", 1),
		"missing segment":   strings.Replace(dialog358(t), " · ctrl+x r to report unwanted prompt", "", 1),
		"segments swapped":  strings.Replace(dialog358(t), footer, "esc to cancel · tab to amend · ctrl+x r to report unwanted prompt", 1),
		"capitalised":       strings.Replace(dialog358(t), footer, "Tab to amend · ctrl+x r to report unwanted prompt · Esc to cancel", 1),
		"old footer longer": with(t, "report unwanted prompt\n", "report unwanted prompt · more\n"),
		"quoted then idle":  dialog358(t) + "\n● quoted above\n" + rule + "\n❯\n" + rule + "\n",
		"quoted then reply": dialog358(t) + "\n● quoted above\n",
	} {
		if screen == dialog358(t) {
			t.Fatalf("%s: the screen was not changed", name)
		}
		g := newRig(t, "claude")
		g.pane.show(screen)
		g.observe(2)
		if len(g.pane.keys) != 0 {
			t.Errorf("%s: pressed %v", name, g.pane.keys)
		}
	}
}

func TestTheOlderWrappedFixtureStaysManual(t *testing.T) {
	b, err := os.ReadFile("../prompt/testdata/claude-2.1.281-dangerous-rm.txt")
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, "claude")
	g.pane.show(string(b))
	g.observe(1)
	if len(g.pane.keys) != 0 {
		t.Fatalf("pressed %v", g.pane.keys)
	}
}
