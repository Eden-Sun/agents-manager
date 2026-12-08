package promptcache_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const line = `{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":130000,"cached_input_tokens":105000,"output_tokens":2400},"last_token_usage":{"input_tokens":30000,"cached_input_tokens":25000,"output_tokens":400},"model_context_window":258400}}}` + "\n"

type rollouts struct {
	ports.TranscriptAccess
	path   string
	remote int
}

func (r *rollouts) LocalCodexRolloutPath(context.Context, ports.BotID, ports.SessionID) (string, bool, error) {
	return r.path, r.path != "", nil
}

func (r *rollouts) RemoteCodexRolloutRead(context.Context, ports.RunID, ports.BotID, ports.SessionID, *uint64, uint64) (*ports.RemoteRollout, bool, error) {
	r.remote++
	return &ports.RemoteRollout{Text: line, Next: uint64(len(line))}, true, nil
}

type recorder struct {
	ports.EventSink
	inner promptcache.LineageTokens
	order []string
}

func (r *recorder) RecordRolloutTokens(ctx context.Context, bot, session string, total promptcache.CodexTotalUsage, contextTokens int64) error {
	r.order = append(r.order, "lineage")
	return r.inner.RecordRolloutTokens(ctx, bot, session, total, contextTokens)
}

func (r *recorder) BotStatusChanged(context.Context, ports.BotID) error {
	r.order = append(r.order, "bot_status")
	return nil
}

func setup(t *testing.T) (*sql.DB, *recorder, *rollouts, promptcache.Refresher, *string) {
	t.Helper()
	dir, _ := testdb.Fresh(t, `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p1','p1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','worker','codex','tok','t');
INSERT INTO lineage_sessions (id, project_id, line, session_id, input_tokens, cached_input_tokens, output_tokens, state, created_at, updated_at)
  VALUES ('l1','p1','web','sess-parent',100000,80000,2000,'checkpoint','t','t');
INSERT INTO lineage_sessions (id, project_id, line, session_id, parent_session_id, state, created_at, updated_at)
  VALUES ('l2','p1','web','sess-child','sess-parent','active','t','t');`)
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	rec := &recorder{inner: lineage.TokenWriter{RW: rw}}
	access := &rollouts{}
	session := "sess-child"
	r := promptcache.Refresher{
		Store:    promptcache.New(portstest.NewFakeClock(0)),
		Files:    localfs.New(),
		BotHost:  func(context.Context, string) (string, error) { return "local", nil },
		Rollouts: access, Lineage: rec, Events: rec,
	}
	return rw, rec, access, r, &session
}

func child(t *testing.T, rw *sql.DB) string {
	t.Helper()
	var in, cached, out int64
	var contextTokens sql.NullInt64
	if err := rw.QueryRow("SELECT input_tokens, cached_input_tokens, output_tokens, context_tokens FROM lineage_sessions WHERE session_id = 'sess-child'").Scan(&in, &cached, &out, &contextTokens); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(in, cached, out, contextTokens.Int64)
}

func rolloutFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout-sess-child.jsonl")
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRefreshWritesLineageBeforeBotStatusAndOnlyWhenTotalsMove(t *testing.T) {
	rw, rec, access, r, session := setup(t)
	ctx := context.Background()
	r.RefreshCodex(ctx, "run-1", "b1", session)
	if got := child(t, rw); got != "0 0 0 0" || len(rec.order) != 0 {
		t.Fatal(got, rec.order)
	}
	access.path = rolloutFile(t)
	r.RefreshCodex(ctx, "run-1", "b1", session)
	if got := child(t, rw); got != "30000 25000 400 30000" {
		t.Fatal(got)
	}
	if !slices.Equal(rec.order, []string{"lineage", "bot_status"}) {
		t.Fatal(rec.order)
	}
	access.path = ""
	r.RefreshCodex(ctx, "run-1", "b1", session)
	if len(rec.order) != 2 || access.remote != 0 {
		t.Fatal(rec.order, access.remote)
	}
}

func TestOnlyANonLocalHostReadsRemotely(t *testing.T) {
	rw, rec, access, r, session := setup(t)
	r.BotHost = func(context.Context, string) (string, error) { return "m4p", nil }
	r.RefreshCodex(context.Background(), "run-1", "b1", session)
	if access.remote != 1 || child(t, rw) != "30000 25000 400 30000" || !slices.Equal(rec.order, []string{"lineage", "bot_status"}) {
		t.Fatal(access.remote, rec.order)
	}
	blank := "  "
	r.RefreshCodex(context.Background(), "run-2", "b1", &blank)
	r.RefreshCodex(context.Background(), "run-3", "b1", nil)
	if access.remote != 1 {
		t.Fatal(access.remote)
	}
}
