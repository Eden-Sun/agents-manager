package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const (
	l7Human  = `{"type":"user","message":{"role":"user","content":"順便看一下 lint"},"origin":{"kind":"human"},"promptSource":"typed","turnOrigin":"human","timestamp":"2026-09-19T10:05:00.000Z"}` + "\n"
	l7Wake   = `{"type":"user","message":{"role":"user","content":"<task-notification>done</task-notification>"},"origin":{"kind":"task-notification"},"timestamp":"2026-09-19T10:06:00.000Z"}` + "\n"
	l7NoKind = `{"type":"user","message":{"role":"user","content":"順便看一下 lint"}}` + "\n"
	l7Screen = "❯ 順便看一下 lint\n──────\n❯\n"
)

func l7Core(t *testing.T) (*core, *l3Pane) {
	t.Helper()
	c, pane := l3Core(t, "")
	ctx := context.Background()
	fence, err := c.hosts.auth.CurrentFence(ctx, "local")
	if err != nil || fence == nil {
		t.Fatal(fence, err)
	}
	hosts := portstest.NewFakeHostRuntime(portstest.NewCallLog())
	hosts.SetFence("local", *fence)
	hosts.SetConnected(*fence, "test", true)
	c.rt.HostRuntime, c.rt.LocalFS = hosts, localfs.New()
	c.lcObs.peers.mu.Lock()
	c.lcObs.peers.identities = l7Home{dir: t.TempDir()}
	c.lcObs.peers.mu.Unlock()
	l7Show(pane, l7Screen)
	return c, pane
}

type l7Home struct {
	observewire.Identities
	dir string
}

func (h l7Home) LocalHome() string { return h.dir }

func l7Show(pane *l3Pane, screen string) {
	pane.edit(func(p *l3Pane) { p.fixed = map[string]string{"%1": screen} })
}

func l7Log(t *testing.T, c *core, log string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "claude-config")
	path := filepath.Join(dir, "projects", "-test", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := json.Marshal(map[string]string{"CLAUDE_CONFIG_DIR": dir})
	if err != nil {
		t.Fatal(err)
	}
	l3Exec(t, c, "UPDATE bots SET env_json=? WHERE id='b'", string(env))
	l3Exec(t, c, "UPDATE runs SET transcript_path=? WHERE id='r'", path)
	return path
}

func l7Run(t *testing.T, c *core, id string) db.Run {
	t.Helper()
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](context.Background(), q, id)
		return err
	}); err != nil || run == nil {
		t.Fatal(run, err)
	}
	return *run
}

func l7TurnsOf(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT origin||' '||status||' '||delivery||' '||COALESCE(run_id,'none') FROM turns ORDER BY rowid")
}

func l7Messages(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT m.role||' '||m.source||' '||COALESCE(t.origin,'none')||' '||m.content FROM messages m LEFT JOIN turns t ON t.id=m.turn_id ORDER BY m.rowid")
}

func TestAPromptTypedInThePaneOpensOneTurnOnTheLiveRunWithItsEcho(t *testing.T) {
	for name, log := range map[string]string{
		"the transcript says a person typed it": l7Wake + l7Human,
		"the transcript does not say who":       l7NoKind,
		"the transcript is empty":               "",
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := l7Core(t)
			l7Log(t, c, log)
			run := l7Run(t, c, "r")
			c.lcPoll.external.Begin(context.Background(), run)
			c.lcPoll.external.Begin(context.Background(), run)
			wantL3(t, "turns", l7TurnsOf(t, c), "external in_flight ok r")
			wantL3(t, "messages", l7Messages(t, c), "user hook external 順便看一下 lint")
		})
	}
}

func TestATurnTheCLIStartsByItselfDoesNotBorrowThePreviousPrompt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, _ := l7Core(t)
	l7Log(t, c, l7Human+l7Wake)
	c.lcPoll.external.Begin(context.Background(), l7Run(t, c, "r"))
	wantL3(t, "turns", l7TurnsOf(t, c), "external in_flight ok r")
	wantL3(t, "messages", l7Messages(t, c))
}

func TestARemoteTranscriptPathThatExistsHereSaysNothingAboutWhoTyped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, _ := l7Core(t)
	path := l7Log(t, c, l7Wake)
	started := func() bool {
		t.Helper()
		var bot *db.Bot
		if err := c.store.Read(func(q db.CoreConn) (err error) {
			bot, err = db.Fetch[db.Bot](context.Background(), q, "b")
			return err
		}); err != nil || bot == nil {
			t.Fatal(bot, err)
		}
		return pollExternalHost{c}.StartedByCLI(context.Background(), *bot, path)
	}
	if !started() {
		t.Fatal("the local transcript is evidence")
	}
	l3Exec(t, c, "UPDATE projects SET host='remote-test' WHERE id='p'")
	if started() {
		t.Fatal("a file on this machine must not speak for a remote bot")
	}
}

func TestAnAlreadyAnsweredPromptLeftOnTheScreenIsNotStoredAgain(t *testing.T) {
	for status, again := range map[string]bool{"completed": false, "completed_fallback": false, "failed": false, "queued": true} {
		t.Run(status, func(t *testing.T) {
			c, pane := l7Core(t)
			l3Exec(t, c, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('old','c','r','web',?,'ok',?)", status, db.Now())
			l3Exec(t, c, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','old','user','順便看一下 lint','web',?)", db.Now())
			c.lcPoll.external.Begin(context.Background(), l7Run(t, c, "r"))
			want := []string{"user web web 順便看一下 lint"}
			if again {
				want = append(want, "user hook external 順便看一下 lint")
			}
			wantL3(t, "turns", l7TurnsOf(t, c), "web "+status+" ok r", "external in_flight ok r")
			wantL3(t, "messages", l7Messages(t, c), want...)

			l3Exec(t, c, "UPDATE turns SET status='completed' WHERE origin='external'")
			l7Show(pane, "❯ 另一句新的話\n──────\n❯\n")
			c.lcPoll.external.Begin(context.Background(), l7Run(t, c, "r"))
			wantL3(t, "messages after a new sentence", l7Messages(t, c), append(want, "user hook external 另一句新的話")...)
		})
	}
}

func TestAnEdgeSeenBeforeTheLockIsJudgedByWhatIsTrueAfterIt(t *testing.T) {
	const nextRun = "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, pane_typed, started_at) VALUES ('r2','b','running','working','%1','l3','test',1,'2026-12-12T01:00:00.000Z')"
	const inFlight = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('web','c','r','web','in_flight','ok','2026-12-12T01:00:00.000Z')"
	for name, tc := range map[string]struct {
		applying bool
		while    []string
		turns    []string
	}{
		"the pane went to a new run":         {false, []string{"UPDATE runs SET state='exited', ended_at='2026-12-12T01:00:00.000Z' WHERE id='r'", nextRun}, nil},
		"the run is stopping":                {false, []string{"UPDATE runs SET state='stopping' WHERE id='r'"}, nil},
		"the run is gone":                    {false, []string{"DELETE FROM runs WHERE id='r'"}, nil},
		"a prompt of ours went out meantime": {false, []string{inFlight}, []string{"web in_flight ok r"}},
		"a setting change ended meantime":    {true, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := l7Core(t)
			ctx := context.Background()
			seen := l7Run(t, c, "r")
			locks := &l7Lock{BotLock: c.rt.BotLock, waiting: make(chan struct{})}
			held, err := c.rt.BotLock.LockBot(ctx, "b")
			if err != nil {
				t.Fatal(err)
			}
			c.rt.BotLock = locks
			c.wirePollExternal(poller.StoreState{Store: c.store})
			leave := func() {}
			if tc.applying {
				leave = c.lcSend.send.LiveWindows.Enter("r", nil)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				c.lcPoll.external.Begin(ctx, seen)
			}()
			<-locks.waiting
			for _, stmt := range tc.while {
				l3Exec(t, c, stmt)
			}
			leave()
			held.Unlock()
			<-done
			wantL3(t, "turns", l7TurnsOf(t, c), tc.turns...)
			wantL3(t, "messages", l7Messages(t, c))
		})
	}
}

type l7Lock struct {
	ports.BotLock
	waiting chan struct{}
}

func (l *l7Lock) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	close(l.waiting)
	return l.BotLock.LockBot(ctx, bot)
}

func TestAnAPIBotHasNoPaneAndGetsNoExternalTurn(t *testing.T) {
	c, _ := l7Core(t)
	l3Exec(t, c, "UPDATE bots SET kind='claude-api' WHERE id='b'")
	c.lcPoll.external.Begin(context.Background(), l7Run(t, c, "r"))
	wantL3(t, "turns", l7TurnsOf(t, c))
}

func TestOurOwnSettingChangeIsNotMistakenForAPromptTypedInThePane(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	effort := "/effort xhigh"
	for name, tc := range map[string]struct {
		screen string
		line   *string
		status string
		open   bool
		want   []string
	}{
		"while the command is being typed":         {"❯ 順便看一下 lint\n──────\n❯\n", &effort, "working", true, nil},
		"right after it with its own echo":         {"❯ /effort xhigh\n──────\n❯\n", &effort, "working", false, nil},
		"right after it with another echo":         {"❯ hello\n──────\n❯\n", &effort, "working", false, []string{"user hook external hello"}},
		"right after it on an idle empty screen":   {"", nil, "idle", false, nil},
		"right after a menu change without echoes": {"", nil, "working", false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, pane := l7Core(t)
			l7Show(pane, tc.screen)
			l3Exec(t, c, "UPDATE runs SET agent_status=? WHERE id='r'", tc.status)
			leave := c.lcSend.send.LiveWindows.Enter("r", tc.line)
			if !tc.open {
				leave()
			}
			c.lcPoll.external.Begin(context.Background(), l7Run(t, c, "r"))
			leave()
			var turns []string
			if tc.want != nil {
				turns = []string{"external in_flight ok r"}
			}
			wantL3(t, "turns", l7TurnsOf(t, c), turns...)
			wantL3(t, "messages", l7Messages(t, c), tc.want...)
		})
	}
}

func TestAnEchoAnotherBotTypedIsMarkedWithItsSender(t *testing.T) {
	c, _ := l7Core(t)
	l3Exec(t, c, "INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES ('from','p','l7-from','claude',1,'h2','t')")
	c.relayStore().Announce("local", "from", "r", "順便看一下 lint", nil)
	c.lcPoll.external.Begin(context.Background(), l7Run(t, c, "r"))
	wantL3(t, "messages", l3Rows(t, c, "SELECT content||' from='||COALESCE(relay_from,'nobody') FROM messages"), "順便看一下 lint from=from")
}
