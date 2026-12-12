package judge

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const seedTS = "2026-09-22T15:00:00.000Z"

func mustExec(t *testing.T, store *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func seedProject(t *testing.T, store *db.CoreStore, id, label string) {
	t.Helper()
	mustExec(t, store, "INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?,?,?)", id, "/srv/"+id, label, "local", seedTS)
}

func seedBot(t *testing.T, store *db.CoreStore, id, project, name, kind, parent, cwd string) {
	t.Helper()
	mustExec(t, store, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, parent_bot_id, cwd) VALUES (?,?,?,?,?,?,?,?)",
		id, project, name, kind, "tok-"+id, seedTS, nullStr(parent), nullStr(cwd))
}

func seedRun(t *testing.T, store *db.CoreStore, id, bot, state, agentStatus, pane, title string) {
	t.Helper()
	mustExec(t, store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_title, started_at) VALUES (?,?,?,?,?,?,?)",
		id, bot, state, agentStatus, nullStr(pane), nullStr(title), seedTS)
}

func seedQueuedTurn(t *testing.T, store *db.CoreStore, turn, bot string) {
	t.Helper()
	mustExec(t, store, "INSERT OR IGNORE INTO conversations (id, bot_id, created_at) VALUES (?,?,?)", "conv-"+bot, bot, seedTS)
	mustExec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES (?,?,'web','queued','pending','派工',?)",
		turn, "conv-"+bot, seedTS)
}

func seedAssignment(t *testing.T, store *db.CoreStore, id, target, text, status string, expectsReview int64) {
	t.Helper()
	mustExec(t, store, "INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, text, status, expects_review, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?)",
		id, supervisorinbox.SupervisorID, target, "crid-"+id, text, status, expectsReview, seedTS, seedTS)
}

func setStatus(t *testing.T, store *db.CoreStore, id, status string) {
	t.Helper()
	mustExec(t, store, "UPDATE supervisor_assignments SET status = ? WHERE id = ?", status, id)
}

func inboxKinds(t *testing.T, store *db.CoreStore) []string {
	t.Helper()
	var out []string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT kind FROM supervisor_inbox ORDER BY rowid")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			out = append(out, k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func inboxPayloads(t *testing.T, store *db.CoreStore, kind string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT payload_json FROM supervisor_inbox WHERE kind = ? ORDER BY rowid", kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

type scriptedLLM struct {
	mu     sync.Mutex
	calls  []string
	bodies []map[string]any
	reply  func(body map[string]any) ([]byte, error)
}

func (s *scriptedLLM) PortMode() ports.Mode { return ports.ModeReplay }

func (s *scriptedLLM) Evaluate(_ context.Context, req ports.JudgeRequest) (ports.JudgeResponse, error) {
	var m map[string]any
	_ = json.Unmarshal(req.Body, &m)
	s.mu.Lock()
	s.calls = append(s.calls, req.Kind)
	s.bodies = append(s.bodies, m)
	reply := s.reply
	s.mu.Unlock()
	body, err := reply(m)
	if err != nil {
		return ports.JudgeResponse{}, err
	}
	return ports.JudgeResponse{Body: body}, nil
}

func (s *scriptedLLM) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func noulReply(question string, p float64) func(map[string]any) ([]byte, error) {
	return func(map[string]any) ([]byte, error) {
		return []byte(`{"model":"jev-1.14.0","answers":{"` + question + `":{"type":"noul","noul":` + ftoa(p) + `}},"usage":{"input_tokens":400}}`), nil
	}
}

func ftoa(p float64) string {
	b, _ := json.Marshal(p)
	return string(b)
}

type fakeDeps struct {
	mu       sync.Mutex
	keyReady bool
	events   []string
	pane     string
	paneOK   bool
	reads    []db.Run
}

func (f *fakeDeps) KeyReady(context.Context) bool { return f.keyReady }

func (f *fakeDeps) Emit(_ context.Context, event string, payload map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *fakeDeps) ReadPane(_ context.Context, run db.Run, _, _ string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, run)
	return f.pane, f.paneOK, nil
}

func cfgFor(enabled bool, projects ...string) Config {
	return Config{Enabled: enabled, Projects: projects, MaxPerHour: 100, Model: "jev-1.14.0"}
}
