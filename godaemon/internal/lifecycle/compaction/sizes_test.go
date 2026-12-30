package compaction

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compactnote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func statusWith(n int64) *string {
	s := fmt.Sprintf(`{"context_window":{"total_input_tokens":%d}}`, n)
	return &s
}

func (e env) insertNote(id, content string) {
	e.t.Helper()
	if _, err := e.raw.Exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,'c','system',?,'system',?)", id, content, db.Now()); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) notesAre(want ...string) {
	e.t.Helper()
	if _, got := e.state(); !slices.Equal(got, want) {
		e.t.Fatalf("notes %q, want %q", got, want)
	}
}

func TestAClaudeNoteShowsBothSizesWhenThePostSizeIsKnown(t *testing.T) {
	e := setup(t, turn("web", "'fix the bug'"))
	e.record(`{"agm_compact":{"trigger":"manual","pre_tokens":321000,"post_tokens":98000}}`)
	e.notesAre("手動 /compact · 已壓縮 32.1 萬 → 9.8 萬")
}

func TestAClaudeNoteWaitsForThePostSizeThenStatuslineFillsItOnce(t *testing.T) {
	e := setup(t, turn("web", "'fix the bug'"))
	e.record(`{"agm_compact":{"trigger":"manual","pre_tokens":321000}}`)
	e.notesAre("手動 /compact · 已壓縮 32.1 萬 →")
	if err := e.SettleFromStatusline(ctx, "b", statusWith(321000), statusWith(321000)); err != nil {
		t.Fatal(err)
	}
	e.notesAre("手動 /compact · 已壓縮 32.1 萬 →")
	if err := e.SettleFromStatusline(ctx, "b", statusWith(321000), statusWith(98000)); err != nil {
		t.Fatal(err)
	}
	e.notesAre("手動 /compact · 已壓縮 32.1 萬 → 9.8 萬")
	if err := e.SettleFromStatusline(ctx, "b", statusWith(98000), statusWith(50000)); err != nil {
		t.Fatal(err)
	}
	e.notesAre("手動 /compact · 已壓縮 32.1 萬 → 9.8 萬")
}

func TestAWarmNoteKeepsItsPrefixAndFillsFromThePostSize(t *testing.T) {
	e := setup(t, turn("external", "NULL"))
	at := e.Clock.Now().Add(-time.Minute)
	e.host.warm = &at
	e.insertNote("w", compactnote.WithSize(db.WarmCompactNotePrefix+"cache 年齡已 45 分鐘，自動送出 /compact（熱壓）", 321000, 0))
	e.record(`{"agm_compact":{"trigger":"manual","pre_tokens":321000,"post_tokens":98000}}`)
	e.notesAre(db.WarmCompactNotePrefix + "cache 年齡已 45 分鐘，自動送出 /compact（熱壓） · 已壓縮 32.1 萬 → 9.8 萬")
	var matched int
	if err := e.raw.QueryRow("SELECT COUNT(*) FROM messages WHERE role = 'system' AND " + db.WarmCompactNoteSQL("content")).Scan(&matched); err != nil || matched != 1 {
		t.Fatal(matched, err)
	}
}

func TestACodexScreenNoteShowsTheBeforeSizeThenFillsItOnce(t *testing.T) {
	e := setup(t, "")
	note, ok, err := e.CodexScreenNote(ctx, "b", "c", "3s", 321000)
	if err != nil || !ok || note != "Codex 已壓縮 · 3s · 32.1 萬 →" {
		t.Fatal(note, ok, err)
	}
	e.insertNote("codex", note)
	if err := e.SettleAfter(ctx, "b", 98000, 0); err != nil {
		t.Fatal(err)
	}
	e.notesAre("Codex 已壓縮 · 3s · 32.1 萬 → 9.8 萬")
	if err := e.SettleAfter(ctx, "b", 50000, 0); err != nil {
		t.Fatal(err)
	}
	e.notesAre("Codex 已壓縮 · 3s · 32.1 萬 → 9.8 萬")
}

func TestASettleOnlyTouchesCompactionNotes(t *testing.T) {
	e := setup(t, "")
	e.insertNote("other", "系統通知 →")
	if err := e.SettleAfter(ctx, "b", 98000, 0); err != nil {
		t.Fatal(err)
	}
	e.notesAre("系統通知 →")
}
