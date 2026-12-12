package attach

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', '/tmp/p', 'p', 'local', 't'), ('q', '/tmp/q', 'q', 'local', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('alfa', 'p', 'alfa', 'claude', 'ta', 't'), ('bravo', 'p', 'bravo', 'claude', 'tb', 't'), ('other', 'q', 'other', 'claude', 'to', 't');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c', 'alfa', 't');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES ('m', 'c', 'user', 'x', 'web', 't');
INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at) VALUES
  ('a1', 'alfa', 'shot.png', 'image/png', 8, '/l/a1', '/p/shot.png', 'local', 'ready', '2026-01-01T00:00:00.000Z'),
  ('a2', 'bravo', 'run.log', 'text/plain', 3, '/l/a2', '/p/run.log', 'local', 'ready', '2026-01-01T00:00:00.000Z'),
  ('a3', 'other', 'x.txt', 'text/plain', 1, '/l/a3', '/q/x.txt', 'local', 'ready', '2026-01-01T00:00:00.000Z'),
  ('a4', 'alfa', 'stage', 'text/plain', 1, '/l/a4', '/p/stage', 'local', 'staging', '2026-01-01T00:00:00.000Z'),
  ('a5', 'alfa', 'bound', 'text/plain', 1, '/l/a5', '/p/bound', 'local', 'ready', '2026-01-01T00:00:00.000Z');
UPDATE attachments SET message_id = 'm' WHERE id = 'a5';
`

var bg = context.Background()

func createdAt(t *testing.T, s *db.CoreStore, id string) string {
	t.Helper()
	var at string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(bg, "SELECT created_at FROM attachments WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&at)
	}); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestAReadyAttachmentInTheProjectResolvesAndIsTouched(t *testing.T) {
	s, _ := testdb.ShadowStore(t, seed)
	got, err := Resolve(bg, s, "alfa", []string{"a1", "a2", "a5"})
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	if got[0] != (Attachment{ID: "a1", Name: "shot.png", Mime: "image/png", Size: 8, Path: "/p/shot.png"}) || got[1].Path != "/p/run.log" {
		t.Fatalf("%+v", got)
	}
	if createdAt(t, s, "a1") == "2026-01-01T00:00:00.000Z" || createdAt(t, s, "a2") == "2026-01-01T00:00:00.000Z" {
		t.Fatal("resolving must refresh created_at so the sweep spares it")
	}
	if createdAt(t, s, "a5") != "2026-01-01T00:00:00.000Z" {
		t.Fatal("a bound attachment keeps its created_at")
	}
}

func TestOnlyTheRecipientsProjectAndReadyRowsResolve(t *testing.T) {
	s, _ := testdb.ShadowStore(t, seed)
	for _, id := range []string{"a3", "a4", "nope"} {
		_, err := Resolve(bg, s, "alfa", []string{"a1", id})
		if err == nil || err.Error() != "unknown attachment `"+id+"`" {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if createdAt(t, s, "a1") != "2026-01-01T00:00:00.000Z" {
		t.Fatal("a failed resolve rolls back the touch")
	}
	if _, err := Resolve(bg, s, "ghost", []string{"a1"}); err != ErrNoSuchBot || err.Error() != "no such bot" {
		t.Fatal(err)
	}
	if got, err := Resolve(bg, s, "ghost", nil); err != nil || got == nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func TestResolveSQLIsRustsWordForWord(t *testing.T) {
	src, err := os.ReadFile("../../../crates/am-base/src/attach.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{resolveSQL, touchSQL, "anyhow::anyhow!(\"no such bot\")", "bail!(\"unknown attachment `{id}`\")"} {
		if !strings.Contains(string(src), q) {
			t.Fatalf("attach.rs no longer has %q", q)
		}
	}
}
