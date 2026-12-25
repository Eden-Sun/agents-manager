package limitmenu

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/surveydismiss"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`

type pane struct {
	screens []string
	keys    [][]string
	reads   int
	fail    bool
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

func menu(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.355-limit-menu-from-binary.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const idle = "⏺ done\n────────────────────\n❯\n────────────────────\n"

var enter = [][]string{{"Enter"}}

func TestEnterOnceForEachAppearanceOfTheMenu(t *testing.T) {
	g := newRig(t, "claude")
	g.pane.show(menu(t))
	g.observe(3)
	if !reflect.DeepEqual(g.pane.keys, enter) {
		t.Fatalf("one appearance: %v", g.pane.keys)
	}
	g.pane.show(idle)
	g.observe(1)
	g.pane.show(menu(t))
	g.observe(1)
	if len(g.pane.keys) != 2 {
		t.Fatalf("a new appearance gets one more press: %v", g.pane.keys)
	}
}

func TestAnUnreadablePaneDoesNotCountAsTheMenuGone(t *testing.T) {
	g := newRig(t, "claude")
	g.pane.show(menu(t))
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
	other := func(t *testing.T) string {
		return strings.Replace(menu(t), "  ❯ 1. Stop and wait for limit to reset\n    2. Request more usage\n",
			"    1. Stop and wait for limit to reset\n  ❯ 2. Request more usage\n", 1)
	}
	for name, set := range map[string]func(t *testing.T, g *rig){
		"mode off":                      func(t *testing.T, g *rig) { g.on = false; g.pane.show(menu(t)) },
		"cursor elsewhere":              func(t *testing.T, g *rig) { g.pane.show(other(t)) },
		"cursor moved before the press": func(t *testing.T, g *rig) { g.pane.show(menu(t), other(t)) },
		"menu gone before the press":    func(t *testing.T, g *rig) { g.pane.show(menu(t), idle) },
		"permission box in fast mode": func(t *testing.T, g *rig) {
			b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.358-shell-c-denied.txt")
			if err != nil {
				t.Fatal(err)
			}
			g.pane.show(string(b))
		},
		"bot busy elsewhere": func(t *testing.T, g *rig) { g.locked = true; g.pane.show(menu(t)) },
		"run no longer running": func(t *testing.T, g *rig) {
			g.pane.show(menu(t))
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
		g.pane.show(menu(t))
		g.observe(1)
		if len(g.pane.keys) != 0 {
			t.Errorf("%s: pressed %v", kind, g.pane.keys)
		}
	}
}
