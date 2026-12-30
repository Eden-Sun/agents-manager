package keepwarm

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compactnote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAStoredSizedWarmNoteStillCountsAsTheWarmNote(t *testing.T) {
	e := newEnv(t)
	bot, run := e.due("b", "claude")
	e.exec(`INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at, done_at, note_written)
VALUES (?, ?, 'warm_compact', ?, 'done', 110, ?, ?, 0)`, bot.ID, minAgo(115), run.ID, minAgo(115), minAgo(115))
	e.systemNote(bot, compactnote.WithSize(WarmCompactNote(110), 321000, 98000), plus(-115))
	e.s.Sweep(e.ctx)
	if len(e.notes.notes) != 0 || e.receipt(bot) != "done/1" {
		t.Fatal(e.notes.notes, e.receipt(bot))
	}
}

func TestAWarmNoteWithASizeKeepsTheWarmPrefix(t *testing.T) {
	note := compactnote.WithSize(WarmCompactNote(110), 321000, 0)
	if !strings.HasPrefix(note, db.WarmCompactNotePrefix) || !strings.HasSuffix(note, " · 已壓縮 32.1 萬 →") {
		t.Fatal(note)
	}
}
