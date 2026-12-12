package botops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

const (
	l34Target  = "fork-target"
	l34Session = "sid-source"
	l34ReqID   = "req-fork"
	l34Run     = "fork-run"
)

type l34StartCall struct {
	bot, session, source string
}

type l34Starter struct {
	world   *rotateWorld
	calls   []l34StartCall
	checked []string
	fail    error
}

func (s *l34Starter) RunAlive(_ context.Context, run db.Run) bool {
	s.checked = append(s.checked, run.ID)
	return run.ID == l34Run
}

func (s *l34Starter) RestartStart(ctx context.Context, id ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if opts.ForkSession == nil || opts.ForkSourceBot == nil || fence != nil {
		return "", fmt.Errorf("unexpected start options: %+v fence=%v", opts, fence)
	}
	s.calls = append(s.calls, l34StartCall{id, *opts.ForkSession, *opts.ForkSourceBot})
	if s.fail != nil {
		return "", s.fail
	}
	_, err := s.world.raw.ExecContext(ctx, `INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at)
		VALUES (?, ?, 'running', 'idle', 'fake-pane', '2026-12-12T00:00:01.000Z')`, l34Run, id)
	return l34Run, err
}

type l34World struct {
	*rotateWorld
	config  *config.Store
	tasks   *portstest.FakeBgTasks
	starter *l34Starter
}

func newL34World(t *testing.T) *l34World {
	t.Helper()
	w := newRotateWorld(t, true)
	project := t.TempDir()
	transcript := filepath.Join(t.TempDir(), "source.jsonl")
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.exec("UPDATE projects SET path=? WHERE id='p1'", project)
	w.exec("UPDATE runs SET native_session_id=?, transcript_path=? WHERE id='r1'", l34Session, transcript)
	cfg, _ := openBotopsConfig(t, fmt.Sprintf(`[[projects]]
id = 'p1'
path = %q
label = 'p1'
[[projects.bots]]
id = 'b1'
name = 'rot'
kind = 'claude'
`, project))
	starter := &l34Starter{world: w}
	tasks := &portstest.FakeBgTasks{}
	t.Cleanup(tasks.Wait)
	w.rt.Config = &projection.Service{Config: cfg, Store: w.store, Owned: botopsOwned{}}
	w.rt.Starter, w.rt.Tasks = starter, tasks
	w.rt.RefuseHandedOff = func(context.Context, string) error { return nil }
	w.rt.InsertSystemNote = func(ctx context.Context, conv, body string) error {
		_, err := w.raw.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, role, content, source, created_at)
			VALUES (?, ?, 'system', ?, 'system', '2026-12-12T00:00:00.000Z')`, db.NewULID(), conv, body)
		return err
	}
	return &l34World{w, cfg, tasks, starter}
}

func (w *l34World) seedOp(state string, hasBot, hasRun bool) {
	w.t.Helper()
	if hasBot {
		if err := w.rt.Config.UpdateAndProject(w.t.Context(), func(cfg *config.Config) error {
			p := projectEntry(cfg, "p1")
			id := l34Target
			p.Bots = append(p.Bots, config.BotCfg{ID: &id, Name: "rot-fork", Kind: "claude", ManagerUse: true})
			return nil
		}); err != nil {
			w.t.Fatal(err)
		}
	}
	if hasRun {
		w.exec(`INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at)
			VALUES (?, ?, 'running', 'idle', 'fake-pane', '2026-12-12T00:00:01.000Z')`, l34Run, l34Target)
	}
	var run any
	if state == "started" {
		run = l34Run
	}
	w.exec(`INSERT INTO fork_ops (client_request_id, source_bot_id, requested_name, target_bot_id, session_id, name, state, run_id, created_at, updated_at)
		VALUES (?, 'b1', '', ?, ?, 'rot-fork', ?, ?, '2026-12-12T00:00:00.000Z', '2026-12-12T00:00:00.000Z')`, l34ReqID, l34Target, l34Session, state, run)
}

func (w *l34World) request(ctx context.Context, id, req, name string) request {
	w.t.Helper()
	return botopsRequest(w.t, ctx, http.MethodPost, id, "fork", fmt.Sprintf(`{"client_request_id":%q,"name":%q}`, req, name), auth.Principal{Kind: auth.User})
}

func (w *l34World) fork(id, req, name string) (int, map[string]any) {
	w.t.Helper()
	return botopsResponse(w.t, w.request(w.t.Context(), id, req, name), w.rt, forkBot)
}

func (w *l34World) counts(bots, ops string) {
	w.t.Helper()
	cfg, err := w.config.Get()
	if err != nil {
		w.t.Fatal(err)
	}
	p := projectEntry(&cfg, "p1")
	rows := w.scalar("SELECT count(*) FROM bots WHERE deleted_at IS NULL")
	plans := w.scalar("SELECT count(*) FROM fork_ops")
	if p == nil || fmt.Sprint(len(p.Bots)) != bots || rows != bots || plans != ops {
		w.t.Fatalf("config=%v DB bots=%s operations=%s; want bots=%s operations=%s", p, rows, plans, bots, ops)
	}
}

type l34FirstTaskGate struct {
	*portstest.FakeBgTasks
	gate *racepoint.Gate
	once sync.Once
}

func (g *l34FirstTaskGate) Go(ctx context.Context, key string, work func(context.Context)) {
	first := false
	g.once.Do(func() { first = true })
	g.FakeBgTasks.Go(ctx, key, func(ctx context.Context) {
		if first {
			g.gate.Hold(ctx)
		}
		work(ctx)
	})
}

type l34ReadingBody struct {
	io.ReadCloser
	reached chan struct{}
	once    sync.Once
}

func (b *l34ReadingBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.reached) })
	return b.ReadCloser.Read(p)
}

type l34Response struct {
	code int
	body map[string]any
}

func (w *l34World) overlappingReplays(t *testing.T) (l34Response, l34Response) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	gate := racepoint.NewGate()
	var released sync.Once
	release := func() { released.Do(gate.Release) }
	defer release()
	w.rt.Tasks = &l34FirstTaskGate{FakeBgTasks: w.tasks, gate: gate}
	start := func(q request) <-chan l34Response {
		out := make(chan l34Response, 1)
		go func() {
			code, body := botopsResponse(t, q, w.rt, forkBot)
			out <- l34Response{code, body}
		}()
		return out
	}
	initial := start(w.request(ctx, "b1", l34ReqID, ""))
	select {
	case <-gate.Reached():
	case <-ctx.Done():
		t.Fatal("first request did not reach the detached worker:", ctx.Err())
	}
	q := w.request(ctx, "b1", l34ReqID, "")
	body := &l34ReadingBody{ReadCloser: q.Body, reached: make(chan struct{})}
	q.Body = body
	replay := start(q)
	select {
	case <-body.reached:
	case <-ctx.Done():
		t.Fatal("replay did not reach the handler:", ctx.Err())
	}
	release()
	wait := func(out <-chan l34Response) l34Response {
		select {
		case res := <-out:
			return res
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return l34Response{}
		}
	}
	return wait(initial), wait(replay)
}

func TestForkReplaysEachPersistedStageWithoutAddingABotOrStartingTwice(t *testing.T) {
	for _, tc := range []struct {
		name, stage    string
		hasBot, hasRun bool
		wantLaunches   int
		wantChecked    []string
	}{
		{"planned", "planned", false, false, 1, nil},
		{"planned_after_config", "planned", true, false, 1, nil},
		{"created", "created", true, false, 1, nil},
		{"created_after_start", "created", true, true, 0, []string{l34Run}},
		{"started", "started", true, true, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newL34World(t)
			w.seedOp(tc.stage, tc.hasBot, tc.hasRun)
			initial, replay := w.overlappingReplays(t)
			first := initial.body
			if initial.code != 200 || replay.code != 200 || !reflect.DeepEqual(first, replay.body) ||
				first["bot_id"] != l34Target || first["name"] != "rot-fork" || first["run_id"] != l34Run || first["start_error"] != nil {
				t.Fatalf("initial=%+v replay=%+v", initial, replay)
			}
			w.counts("2", "1")
			if len(w.starter.calls) != tc.wantLaunches || !reflect.DeepEqual(w.starter.checked, tc.wantChecked) ||
				w.scalar("SELECT state FROM fork_ops WHERE client_request_id=?", l34ReqID) != "started" ||
				w.scalar("SELECT count(*) FROM runs WHERE bot_id=?", l34Target) != "1" {
				t.Fatalf("start calls=%v alive checks=%v", w.starter.calls, w.starter.checked)
			}
			if tc.wantLaunches == 1 && w.starter.calls[0] != (l34StartCall{l34Target, l34Session, "b1"}) {
				t.Fatalf("start call %v", w.starter.calls[0])
			}
		})
	}
}

func TestForkRejectsAnExistingRequestIDWithADifferentSourceOrName(t *testing.T) {
	w := newL34World(t)
	if err := w.rt.Config.UpdateAndProject(t.Context(), func(cfg *config.Config) error {
		id := "other"
		p := projectEntry(cfg, "p1")
		p.Bots = append(p.Bots, config.BotCfg{ID: &id, Name: "other", Kind: "claude", ManagerUse: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := w.fork("b1", l34ReqID, "one"); code != 200 {
		t.Fatalf("original fork=%d %v", code, body)
	}
	for _, tc := range []struct{ label, id, name string }{{"name", "b1", "two"}, {"source", "other", "one"}} {
		t.Run(tc.label, func(t *testing.T) {
			code, body := w.fork(tc.id, l34ReqID, tc.name)
			if code != 409 || body["reason"] != "request_mismatch" || body["client_request_id"] != l34ReqID {
				t.Fatalf("fork=%d %v", code, body)
			}
			w.counts("3", "1")
			if len(w.starter.calls) != 1 {
				t.Fatalf("start calls %v", w.starter.calls)
			}
		})
	}
}

func TestForkKeepsTheCreatedBotAndItsStartErrorForTheRetry(t *testing.T) {
	w := newL34World(t)
	w.starter.fail = errors.New("injected fork start failure")
	code, first := w.fork("b1", l34ReqID, "")
	code2, again := w.fork("b1", l34ReqID, "")
	reason, _ := first["start_error"].(string)
	if code != 200 || code2 != 200 || !reflect.DeepEqual(first, again) || first["run_id"] != nil ||
		!strings.Contains(reason, w.starter.fail.Error()) || len(w.starter.calls) != 1 {
		t.Fatalf("first=%d %v retry=%d %v start calls=%v", code, first, code2, again, w.starter.calls)
	}
	w.counts("2", "1")
	if w.scalar("SELECT state FROM fork_ops WHERE client_request_id=?", l34ReqID) != "failed" ||
		w.scalar("SELECT start_error FROM fork_ops WHERE client_request_id=?", l34ReqID) != reason ||
		w.scalar("SELECT id FROM bots WHERE name='rot-fork'") != first["bot_id"] {
		t.Fatal("the failed start did not preserve its created bot and reason")
	}
}

func TestForkPicksTheNextNameWhenAChildAlreadyHasTheRequestedName(t *testing.T) {
	w := newL34World(t)
	w.exec(`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id)
		VALUES ('child','p1','rot-fork','claude','fixture-child','t','child','b1')`)
	code, body := w.fork("b1", l34ReqID, "")
	if code != 200 || body["name"] != "rot-fork-1" || body["start_error"] != nil ||
		w.scalar("SELECT name FROM bots WHERE id='child'") != "rot-fork" ||
		w.scalar("SELECT name FROM bots WHERE id=?", body["bot_id"]) != "rot-fork-1" || len(w.starter.calls) != 1 {
		t.Fatalf("fork=%d %v start calls=%v", code, body, w.starter.calls)
	}
	cfg, err := w.config.Get()
	if err != nil {
		t.Fatal(err)
	}
	p := projectEntry(&cfg, "p1")
	if len(p.Bots) != 2 || p.Bots[0].Name != "rot" || p.Bots[1].Name != "rot-fork-1" {
		t.Fatalf("fork was not placed below its source: %+v", p.Bots)
	}
}

func TestForkStartsWithTheSourceSessionAfterTheRequestDisconnects(t *testing.T) {
	w := newL34World(t)
	w.seedOp("planned", false, false)
	deadline, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	ctx, hooks := racepoint.With(ctx)
	gate := racepoint.NewGate()
	var released sync.Once
	release := func() { released.Do(gate.Release) }
	defer release()
	hooks.Arm(pointForkAfterBotChanged, l34Target, gate.Hold)
	q := w.request(ctx, "b1", l34ReqID, "")
	done := make(chan error, 1)
	go func() {
		_, err := forkBot(ctx, w.rt, q)
		done <- err
	}()
	select {
	case <-gate.Reached():
	case err := <-done:
		t.Fatalf("fork returned before the start barrier: %v", err)
	case <-deadline.Done():
		t.Fatal(deadline.Err())
	}
	w.counts("2", "1")
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("client result = %v", err)
		}
	case <-deadline.Done():
		t.Fatal(deadline.Err())
	}
	release()
	w.tasks.Wait()
	if w.scalar("SELECT state FROM fork_ops WHERE client_request_id=?", l34ReqID) != "started" ||
		w.scalar("SELECT state FROM runs WHERE bot_id=?", l34Target) != "running" ||
		!reflect.DeepEqual(w.starter.calls, []l34StartCall{{l34Target, l34Session, "b1"}}) {
		t.Fatalf("detached fork did not start with the recorded source: starts=%v", w.starter.calls)
	}
}
