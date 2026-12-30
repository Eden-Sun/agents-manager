package poller

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/compaction"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitbanner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fbHost struct {
	mu         sync.Mutex
	screens    map[string]string
	columns    map[string]uint32
	agyHold    bool
	noClient   bool
	agyBusy    *agybusy.Tracker
	recorder   compaction.Recorder
	warmAt     *time.Time
	agyText    map[string]string
	settle     func(bot db.Bot, run db.Run, turn db.Turn) (bool, bool)
	refresh    func(run db.Run) (db.Run, bool)
	shadow     []string
	marked     []string
	turns      []ports.TurnID
	added      []db.Message
	compactEnd []ports.RunID
	forgot     []ports.RunID
	statuses   []ports.BotID
}

type fbPane struct {
	h *fbHost
}

func (p fbPane) Read(_ context.Context, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	return ports.HerdrPaneRead{Text: p.h.screens[pane], PaneID: pane, Source: string(source), Revision: 7}, nil
}

func (p fbPane) Columns(_ context.Context, pane string) (uint32, bool) {
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	w, ok := p.h.columns[pane]
	return w, ok
}

func (h *fbHost) RefreshCodexSession(_ context.Context, run db.Run, _ db.Bot, _ ports.TurnID) (db.Run, bool) {
	if h.refresh != nil {
		return h.refresh(run)
	}
	return db.Run{}, false
}

func (h *fbHost) SettleTranscript(_ context.Context, bot db.Bot, run db.Run, turn db.Turn) (bool, bool) {
	if h.settle != nil {
		return h.settle(bot, run, turn)
	}
	return false, false
}

func (h *fbHost) FallbackPane(context.Context, db.Run) (FallbackPane, error) {
	if h.noClient {
		return nil, nil
	}
	return fbPane{h}, nil
}

func (h *fbHost) AgyShouldHold(ctx context.Context, run db.Run, turn ports.TurnID, scr string) bool {
	if h.agyBusy != nil {
		return h.agyBusy.ShouldHold(ctx, run, turn, scr)
	}
	return h.agyHold
}

func (h *fbHost) AgyTranscript(_ context.Context, run db.Run) (string, bool) {
	t, ok := h.agyText[run.ID]
	return t, ok
}

func (h *fbHost) CodexScreenNote(ctx context.Context, bot ports.BotID, conversation, runID, duration string) (string, bool, error) {
	return h.recorder.CodexScreenNote(ctx, bot, conversation, duration, 0)
}

type recorderHost struct{ h *fbHost }

func (r recorderHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return false }

func (r recorderHost) LastWarmCompactAt(context.Context, ports.BotID) (*time.Time, error) {
	return r.h.warmAt, nil
}

func (r recorderHost) EmitMessageAdded(context.Context, ports.BotID, db.Message) {}

func (r recorderHost) EmitTurn(context.Context, ports.TurnID) {}

func (r recorderHost) ScheduleFlushQueued(ports.BotID) {}

func (r recorderHost) EmitBotStatus(context.Context, ports.BotID) {}

func (h *fbHost) MarkCodexLimitHit(_ context.Context, bot db.Bot, line string) error {
	h.marked = append(h.marked, "codex:"+bot.ID+":"+line)
	return nil
}

func (h *fbHost) MarkAgyLimitHit(_ context.Context, bot db.Bot, line string) error {
	h.marked = append(h.marked, "agy:"+bot.ID+":"+line)
	return nil
}

func (h *fbHost) ShadowLimitHit(_ context.Context, bot db.Bot, _ ports.RunID, line, _ string) {
	h.shadow = append(h.shadow, bot.ID+":"+line)
}

func (h *fbHost) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.added = append(h.added, m)
}

func (h *fbHost) EmitTurn(_ context.Context, turn ports.TurnID) { h.turns = append(h.turns, turn) }

func (h *fbHost) EndCompacting(_ context.Context, run ports.RunID, _ ports.BotID) {
	h.compactEnd = append(h.compactEnd, run)
}

func (h *fbHost) ForgetCompacting(run ports.RunID) { h.forgot = append(h.forgot, run) }

func (h *fbHost) EmitBotStatus(_ context.Context, bot ports.BotID) {
	h.statuses = append(h.statuses, bot)
}

type fbEnv struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	host    *fbHost
	close   *portstest.FakeTurnCloseServices
	calls   *portstest.CallLog
	fb      *Fallbacker
	dataDir string
	banners *limitbanner.Table
	clock   *portstest.FakeClock
	path    string
}

const fbSeed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`

func newFB(t *testing.T) *fbEnv {
	t.Helper()
	store, path := testdb.ShadowStore(t, fbSeed)
	e := &fbEnv{t: t, ctx: context.Background(), store: store, path: path, dataDir: t.TempDir(), banners: limitbanner.NewTable(),
		host: &fbHost{screens: map[string]string{}, columns: map[string]uint32{}, agyText: map[string]string{}}}
	e.calls = portstest.NewCallLog()
	e.close = portstest.NewFakeTurnCloseServices(e.calls)
	clock := portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli()))
	files := localfs.New()
	e.clock = clock
	e.host.agyBusy = agybusy.New(store, clock, nil)
	e.host.recorder = compaction.Recorder{DB: store, Clock: clock, Files: localfs.New(), Host: recorderHost{e.host}}
	e.fb = NewFallbacker(FallbackDeps{DB: store, Parser: claude.Parser{}, Banners: e.banners, Close: e.close, Host: e.host,
		Files: files, Rollouts: codexrollout.NewScanner(files, clock), CodexHome: e.codexHome})
	return e
}

func (e *fbEnv) codexHome(ctx context.Context, bot db.Bot) (string, bool) {
	var env map[string]string
	if serdejson.UnmarshalString(bot.EnvJSON, &env) == nil && env["CODEX_HOME"] != "" {
		return env["CODEX_HOME"], true
	}
	return "", false
}

func (e *fbEnv) exec(query string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, query, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

func (e *fbEnv) bot(name, kind string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,?,?,?)", id, "p", name, kind, "tok-"+id, db.Now())
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?)", "conv-"+id, id, db.Now())
	return id
}

func (e *fbEnv) conv(bot string) string { return "conv-" + bot }

func (e *fbEnv) fakeRun(bot string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)", id, bot, "pane-"+bot, db.Now())
	return id
}

func (e *fbEnv) aTurn(bot, run, status string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES (?,?,?,'web',?,'ok','派工',?)", id, e.conv(bot), run, status, db.Now())
	time.Sleep(time.Millisecond)
	return id
}

func (e *fbEnv) insertMessage(conv string, turn *string, role, content, source string) {
	e.t.Helper()
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES (?,?,?,?,?,?,0,?)", db.NewULID(), conv, turn, role, content, source, db.Now())
	time.Sleep(time.Millisecond)
}

func (e *fbEnv) setScreen(bot, text string) {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	e.host.screens["pane-"+bot] = text
}

func (e *fbEnv) try(run, turn string) bool {
	e.t.Helper()
	tid := ports.TurnID(turn)
	ok, err := e.fb.TryFallback(e.ctx, ports.RunID(run), &tid)
	if err != nil {
		e.t.Fatalf("try_fallback: %v", err)
	}
	return ok
}

func (e *fbEnv) strings(query string, args ...any) []string {
	e.t.Helper()
	var out []string
	err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s sql.NullString
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s.String)
		}
		return rows.Err()
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *fbEnv) one(query string, args ...any) string {
	e.t.Helper()
	got := e.strings(query, args...)
	if len(got) != 1 {
		e.t.Fatalf("%s: %d rows", query, len(got))
	}
	return got[0]
}

func (e *fbEnv) nullable(query string, args ...any) *string {
	e.t.Helper()
	var out *string
	err := e.store.Read(func(q db.CoreConn) error {
		var s sql.NullString
		if _, err := scanOne(e.ctx, q, query, args, &s); err != nil {
			return err
		}
		if s.Valid {
			out = &s.String
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *fbEnv) status(turn string) string { return e.one("SELECT status FROM turns WHERE id=?", turn) }

func (e *fbEnv) replies(turn string) []string {
	return e.strings("SELECT content FROM messages WHERE turn_id=? AND role='assistant'", turn)
}

func (e *fbEnv) replyRows(turn string) [][3]string {
	e.t.Helper()
	var out [][3]string
	err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, "SELECT content, source, incomplete FROM messages WHERE turn_id=? AND role='assistant'", turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r [3]string
			if err := rows.Scan(&r[0], &r[1], &r[2]); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *fbEnv) writeRollout(name, session, day, body string) string {
	e.t.Helper()
	home := filepath.Join(e.dataDir, name)
	dir := filepath.Join(home, "sessions", day)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		e.t.Fatal(err)
	}
	stamp := strings.ReplaceAll(day, "/", "-")
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+stamp+"T01-00-00-"+session+".jsonl"), []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return home
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
