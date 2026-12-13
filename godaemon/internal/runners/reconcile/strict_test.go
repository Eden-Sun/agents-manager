package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAutostartStartsNothingWhenAnyLiveBotRowCannotBeDecoded(t *testing.T) {
	re := newRunnerEnv(t)
	cli := re.autostartBot("strict-auto-cli", "claude")
	other := re.bot("strict-auto-other", "claude", "p-local")
	re.exec("UPDATE bots SET persona=X'70' WHERE id=?", other)
	var owed map[string]int64
	if re.r.autostartPass(context.Background(), "local", &owed, db.Now()) {
		t.Fatal("a bot row with a BLOB text column fails the whole listing, as Rust's db::live_bots does")
	}
	if re.activeRunID(cli) != "" {
		t.Fatal("no bot starts on a pass whose bot list could not be read")
	}
	re.exec("UPDATE bots SET persona=NULL WHERE id=?", other)
	if !re.r.autostartPass(context.Background(), "local", &owed, db.Now()) || re.activeRunID(cli) == "" {
		t.Fatal("once the row decodes the pass completes and starts the bot")
	}
}

func TestPaneReadsRejectBlobColumnsLikeSqlx(t *testing.T) {
	se := newScanEnv(t)
	ctx := context.Background()
	at := isoIn(-time.Hour)
	se.exec("INSERT INTO panes (pane_id, host, kind, owned_by, scratch, orphaned, last_output_at, first_seen, last_seen, label, foreground) VALUES ('w1:pB','local','shell','none',0,0,?,?,?,X'78',X'78')",
		at, at, at)
	err := se.store.Read(func(q db.CoreConn) error {
		_, err := scratchCandidates(ctx, q, "local")
		return err
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("scratch candidates: %v, want ErrColumnDecode", err)
	}
	if _, err := se.s.NotifyCount(ctx, "local"); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("notify rows: %v, want ErrColumnDecode", err)
	}
}
