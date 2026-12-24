//go:build unix

package admin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func budgetRemoteEnv(t *testing.T) (*testEnv, *FencedConn, *fakeInfo, *shTransport, string, string) {
	t.Helper()
	scratch := t.TempDir()
	ws := filepath.Join(scratch, "shared-bots/far")
	ob := filepath.Join(scratch, ".config/agents-manager/outbox/b9")
	for _, d := range []string{filepath.Join(ws, "inbox"), ob} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := newTestEnv(t, fmt.Sprintf(`
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p9','/far','p9','far','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b9','p9','b9','claude','tok','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b9','restricted','%s','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b1','restricted','/tmp/ws-local','t');`, ws))
	conn, _, info, tr := newTestConn(scratch, "far")
	e.conns["far"] = conn
	return e, conn, info, tr, ws, ob
}

func TestTheRemoteBudgetMeasuresTheSharedBotOnItsHostAndNamesThatConnection(t *testing.T) {
	ctx := context.Background()
	e, conn, _, _, ws, ob := budgetRemoteEnv(t)
	if err := os.WriteFile(filepath.Join(ws, "inbox/up.bin"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ob, "out.bin"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	b := RemoteBudget{Env: e}
	at, m, err := b.Measure(ctx, "b9")
	if err != nil {
		t.Fatal(err)
	}
	if at != (core.Place{Workspace: ws, Host: "far", Conn: connKey(conn)}) {
		t.Fatalf("place %+v", at)
	}
	if m.Files != 2 || m.WorkspaceBytes < 8192 || m.OutboxBytes < 4096 || m.Truncated {
		t.Fatalf("%+v", m)
	}
	if key, ok := b.ConnKey(ctx, "far"); !ok || key != at.Conn {
		t.Fatalf("conn key %q %v", key, ok)
	}
}

func TestTheRemoteBudgetTellsConnectionsAndHostsApart(t *testing.T) {
	ctx := context.Background()
	e, conn, info, _, _, _ := budgetRemoteEnv(t)
	b := RemoteBudget{Env: e}
	first, _ := b.ConnKey(ctx, "far")
	if !b.Connected(ctx, "far") {
		t.Fatal("connected host")
	}
	again := *conn
	again.Fence.Ticket++
	e.conns["far"] = &again
	if same, ok := b.ConnKey(ctx, "far"); !ok || same != first {
		t.Fatalf("the same connection handed out again keeps its key: %q %q", first, same)
	}
	replaced := *conn
	replaced.Fence.Generation++
	e.conns["far"] = &replaced
	if second, ok := b.ConnKey(ctx, "far"); !ok || second == first {
		t.Fatalf("a replaced connection gets a new key: %q %q", first, second)
	}
	if _, ok := b.ConnKey(ctx, "nowhere"); ok {
		t.Fatal("an unknown host has no connection")
	}
	if b.Connected(ctx, "nowhere") {
		t.Fatal("an unknown host is not connected")
	}
	e.conns["nil"] = nil
	if _, ok := b.ConnKey(ctx, "nil"); ok {
		t.Fatal("a nil connection has no key")
	}
	if b.Connected(ctx, "nil") {
		t.Fatal("a nil connection is not connected")
	}
	info.connected.Store(false)
	if b.Connected(ctx, "far") {
		t.Fatal("a dropped host is not connected")
	}
	if _, ok := b.ConnKey(ctx, "far"); !ok {
		t.Fatal("a dropped host still names its connection, like Rust host_conn")
	}
	if _, _, err := b.Measure(ctx, "b9"); err == nil {
		t.Fatal("a dropped host cannot be measured")
	}
}

func TestTheRemoteBudgetRefusesLocalAndUnknownBots(t *testing.T) {
	ctx := context.Background()
	e, _, _, tr, _, _ := budgetRemoteEnv(t)
	b := RemoteBudget{Env: e}
	if _, _, err := b.Measure(ctx, "b1"); err != core.ErrUnavailable {
		t.Fatalf("a local share is not measured remotely: %v", err)
	}
	if _, _, err := b.Measure(ctx, "b2"); err == nil {
		t.Fatal("a bot that is not shared is not measured")
	}
	if err := b.PruneOutbox(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	if err := b.PruneOutbox(ctx, "b2"); err != nil {
		t.Fatal(err)
	}
	if n := tr.calls.Load(); n != 0 {
		t.Fatalf("no script runs for local or unknown bots: %d", n)
	}
}

func TestTheRemoteBudgetPrunesTheOutboxWithTheSharePolicy(t *testing.T) {
	ctx := context.Background()
	e, conn, _, tr, _, ob := budgetRemoteEnv(t)
	st := &scriptedTransport{inner: tr}
	conn.IO = st
	if err := (RemoteBudget{Env: e}).PruneOutbox(ctx, "b9"); err != nil {
		t.Fatal(err)
	}
	want := PruneOutboxScript(ob, 14, 500*1024*1024, 1000)
	if sent := st.Sent(); len(sent) != 1 || sent[0] != want {
		t.Fatalf("one prune with the share policy on the bot's outbox: %d scripts", len(sent))
	}
	st.override = func(string) ([]byte, error, bool) {
		return []byte("AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n"), nil, true
	}
	if err := (RemoteBudget{Env: e}).PruneOutbox(ctx, "b9"); err == nil {
		t.Fatal("a refused prune is reported")
	}
}

func TestTheSharePruneLimitsMatchRust(t *testing.T) {
	if ShareKeepDays != 14 || ShareOutboxMaxBytes != 500*1024*1024 || ShareOutboxMaxFiles != 1000 {
		t.Fatal("am_base::outbox SHARE_KEEP_DAYS／SHARE_OUTBOX_MAX_BYTES／SHARE_OUTBOX_MAX_FILES")
	}
}

func TestTheRemoteBudgetReportsAMeasurementItCannotTrust(t *testing.T) {
	ctx := context.Background()
	e, conn, _, tr, _, _ := budgetRemoteEnv(t)
	st := &scriptedTransport{inner: tr}
	conn.IO = st
	st.override = func(script string) ([]byte, error, bool) {
		if strings.Contains(script, "MEASURE") {
			return []byte("AM_RFS1\nMEASURE 7\n1 2 3 0\n"), nil, true
		}
		return nil, nil, false
	}
	if _, _, err := (RemoteBudget{Env: e}).Measure(ctx, "b9"); err == nil {
		t.Fatal("an incomplete frame is not a measurement")
	}
}
