package dangerousrm

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const rmSeed = `
INSERT INTO projects (id,path,label,host,created_at) VALUES ('project','/fixture','fixture','local','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('bot','project','fixture','claude','fake-token','t');
INSERT INTO runs (id,bot_id,state,agent_status,pane_id,herdr_session,started_at) VALUES ('run','bot','running','idle','pane','fixture-session','t');
`

func rmScreen(command string) string {
	return " Bash command\n │ " + command + "\n Dangerous rm operation on statically-unresolvable target: command substitution output\n This action will automatically deny\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel\n"
}

const rmDenied = "⎿  User rejected the action\n❯ \n  ⏵⏵ accept edits on"

type rmEffects struct {
	screen        string
	notes         []messages.NewMessage
	status, flush []ports.BotID
}

func (f *rmEffects) PortMode() ports.Mode { return ports.ModeReplay }

func (f *rmEffects) ReadRunPane(context.Context, ports.BotID, *ports.SessionID, string, ports.PaneReadSource, uint32) (*string, error) {
	return &f.screen, nil
}

func (f *rmEffects) Insert(_ context.Context, m messages.NewMessage) (db.Message, error) {
	f.notes = append(f.notes, m)
	return db.Message{}, nil
}

func (f *rmEffects) EmitBotStatus(_ context.Context, bot ports.BotID) {
	f.status = append(f.status, bot)
}

func (f *rmEffects) ScheduleFlushQueued(bot ports.BotID) {
	f.flush = append(f.flush, bot)
}

type rmTest struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	watch   *Watcher
	effects *rmEffects
}

func newRMTest(t *testing.T) rmTest {
	t.Helper()
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, rmSeed)
	effects := &rmEffects{}
	s, err := New(Deps{Store: store, Messages: effects, Status: effects, Flush: effects})
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWatcher(ctx, s, WatchDeps{Panes: effects, Tasks: &portstest.FakeBgTasks{}, Clock: portstest.NewFakeClock(0)})
	if err != nil {
		t.Fatal(err)
	}
	return rmTest{t, ctx, store, w, effects}
}

func (f rmTest) run() db.Run {
	f.t.Helper()
	var r *db.Run
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](f.ctx, q, "run")
		return err
	}); err != nil || r == nil {
		f.t.Fatalf("run: %v, %v", r, err)
	}
	return *r
}

func (f rmTest) show(r db.Run, screen string) {
	f.effects.screen = screen
	f.watch.Observe(f.ctx, r)
}

func TestDangerousRmReplayAndAutoDenial(t *testing.T) {
	f := newRMTest(t)
	command := "rm -f /fake/example-a"
	f.show(f.run(), rmScreen(command))
	f.show(f.run(), rmScreen(command))
	if f.run().AgentStatus != "blocked" || !f.watch.s.IsOpen("run") || len(f.effects.notes) != 1 ||
		f.effects.notes[0].Role != "system" || !strings.Contains(f.effects.notes[0].Content, command) ||
		!slices.Equal(f.effects.status, []ports.BotID{"bot"}) || len(f.effects.flush) != 0 {
		t.Fatalf("warning: run=%+v effects=%+v", f.run(), f.effects)
	}
	f.show(f.run(), rmDenied)
	f.show(f.run(), rmDenied)
	if f.run().AgentStatus != "idle" || f.watch.s.IsOpen("run") || len(f.effects.notes) != 2 ||
		f.effects.notes[1].Content != ClosedNote || !slices.Equal(f.effects.status, []ports.BotID{"bot", "bot"}) ||
		!slices.Equal(f.effects.flush, []ports.BotID{"bot"}) {
		t.Fatalf("auto denial: run=%+v effects=%+v", f.run(), f.effects)
	}
}

func TestTheUnverifiedRemovalPromptBlocksAndTellsTheUser(t *testing.T) {
	const unsure = "claude 無法確認這個指令會不會誤刪檔案"
	for name, want := range map[string][]string{
		"unverified-rm":     {unsure, "for i in A B; do"},
		"rm-not-ruled-out":  {unsure, "for i in A B; do"},
		"shell-c-unchecked": {unsure, "bash -lc $'rm -rf"},
		"rmdir":             {"claude 要執行危險的 rmdir", "目標：/\n", "rmdir /"},
	} {
		blocksAndTells(t, "claude-2.1.358-"+name+".txt", want)
	}
}

func blocksAndTells(t *testing.T, name string, want []string) {
	t.Helper()
	screen, err := os.ReadFile("../tuiprompts/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	f := newRMTest(t)
	f.show(f.run(), string(screen))
	f.show(f.run(), string(screen))
	if f.run().AgentStatus != "blocked" || !f.watch.s.IsOpen("run") || len(f.effects.notes) != 1 || !slices.Equal(f.effects.status, []ports.BotID{"bot"}) {
		t.Fatalf("run=%+v effects=%+v", f.run(), f.effects)
	}
	note := f.effects.notes[0].Content
	for _, part := range append(want, "daemon 不會替你按") {
		if !strings.Contains(note, part) {
			t.Errorf("%s: %q is missing from %s", name, part, note)
		}
	}
	if strings.Contains(note, "無法確認") && strings.Contains(note, "目標：") {
		t.Errorf("%s: %s", name, note)
	}
}

func TestDangerousRmCloseRespectsNewerHerdrBlock(t *testing.T) {
	f := newRMTest(t)
	f.show(f.run(), rmScreen("rm -f /fake/example-a"))
	f.watch.s.OnHerdrStatus("run")
	f.show(f.run(), rmDenied)
	if f.run().AgentStatus != "blocked" || f.watch.s.IsOpen("run") || len(f.effects.notes) != 2 ||
		f.effects.notes[1].Content != ClosedNote || !slices.Equal(f.effects.status, []ports.BotID{"bot"}) ||
		!slices.Equal(f.effects.flush, []ports.BotID{"bot"}) {
		t.Fatalf("newer herdr block: run=%+v effects=%+v", f.run(), f.effects)
	}
}

func TestDangerousRmSameWarningWithAnotherCommandRenotifies(t *testing.T) {
	f := newRMTest(t)
	f.show(f.run(), rmScreen("rm -f /fake/example-a"))
	f.show(f.run(), rmScreen("rm -f /fake/example-b"))
	if f.run().AgentStatus != "blocked" || len(f.effects.notes) != 2 ||
		!strings.Contains(f.effects.notes[1].Content, "rm -f /fake/example-b") ||
		!slices.Equal(f.effects.status, []ports.BotID{"bot"}) || len(f.effects.flush) != 0 {
		t.Fatalf("new command: run=%+v effects=%+v", f.run(), f.effects)
	}
}

func TestDangerousRmStaleScreenCanNeitherOpenNorCloseAnEndedRun(t *testing.T) {
	for _, wasOpen := range []bool{false, true} {
		name := "open"
		if wasOpen {
			name = "close"
		}
		t.Run(name, func(t *testing.T) {
			f := newRMTest(t)
			warning := rmScreen("rm -f /fake/example-a")
			if wasOpen {
				f.show(f.run(), warning)
			}
			stale := f.run()
			if err := f.store.Write(f.ctx, func(q db.CoreConn) error {
				_, err := q.ExecContext(f.ctx, "UPDATE runs SET state='stopped' WHERE id='run'")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f.effects.notes, f.effects.status, f.effects.flush = nil, nil, nil
			if wasOpen {
				warning = rmDenied
			}
			f.show(stale, warning)
			if f.run().AgentStatus != stale.AgentStatus || f.watch.s.IsOpen("run") ||
				len(f.effects.notes)+len(f.effects.status)+len(f.effects.flush) != 0 {
				t.Fatalf("late screen: run=%+v effects=%+v", f.run(), f.effects)
			}
		})
	}
}

func TestAnAutoApprovedDialogIsNeitherAnnouncedNorMarkedBlocked(t *testing.T) {
	f := newRMTest(t)
	auto := "rm -f /fake/example-a"
	f.watch.s.d.Auto = func(runID string, rm tuiprompts.DangerousRm) bool { return runID == "run" && rm.Command == auto }
	f.show(f.run(), rmScreen(auto))
	rm, _ := tuiprompts.DangerousRmPrompt(rmScreen(auto))
	if f.watch.s.NotifyOnce(f.ctx, f.run(), rm) || f.run().AgentStatus != "idle" || f.watch.s.IsOpen("run") ||
		len(f.effects.notes) != 0 || len(f.effects.status) != 0 {
		t.Fatalf("auto-approved: run=%+v effects=%+v", f.run(), f.effects)
	}
	f.show(f.run(), rmDenied)
	if len(f.effects.notes) != 0 || len(f.effects.flush) != 0 {
		t.Fatalf("closing an unannounced dialog: %+v", f.effects)
	}
	f.show(f.run(), rmScreen("rm -f /fake/example-b"))
	f.show(f.run(), rmScreen(auto))
	if f.run().AgentStatus != "blocked" || len(f.effects.notes) != 2 || !strings.Contains(f.effects.notes[1].Content, auto) {
		t.Fatalf("a refused dialog, and one that follows it while the run is still held: run=%+v effects=%+v", f.run(), f.effects)
	}
}
