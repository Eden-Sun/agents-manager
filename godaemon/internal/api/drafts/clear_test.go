package drafts

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type emitted struct {
	mu   sync.Mutex
	list []updated
}

func (e *emitted) Emit(_ context.Context, kind string, payload any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if kind == "draft_updated" {
		e.list = append(e.list, payload.(updated))
	}
	return nil
}

func TestClearShellLeavesATombstoneAndTellsOtherBrowsersOnce(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('shell:mac2/w1:p3', 'npm test', 2, '2026-12-01T00:00:00.000Z'), ('shell:mac2/w1:p4', 'keep', 1, '2026-12-01T00:00:00.000Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ev := &emitted{}
	ClearShell(ctx, store, ev, "mac2", "w1:p3")
	ClearShell(ctx, store, ev, "mac2", "w1:p3")
	ClearShell(ctx, store, ev, "mac2", "never")
	if len(ev.list) != 1 || ev.list[0].Key != "shell:mac2/w1:p3" || ev.list[0].Text != "" || ev.list[0].Rev != 3 || ev.list[0].ClientID != "" {
		t.Fatalf("emitted = %+v", ev.list)
	}
	var texts []string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT key || '=' || text || ':' || rev FROM composer_drafts ORDER BY key")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			texts = append(texts, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(texts, ",") != "shell:mac2/w1:p3=:3,shell:mac2/w1:p4=keep:1" {
		t.Fatalf("rows = %v", texts)
	}
}

func TestClearDraftSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	b, err := os.ReadFile("../../../../daemon/src/drafts.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Join(strings.Fields(string(b)), " ")
	if !strings.Contains(src, `"`+strings.Join(strings.Fields(clearDraftSQL), " ")+`"`) {
		t.Error("clearDraftSQL is not verbatim in drafts.rs")
	}
	if !strings.Contains(string(b), `format!("shell:{host}/{pane_id}")`) || ShellKey("h", "p") != "shell:h/p" {
		t.Error("shell_key drifted")
	}
}
