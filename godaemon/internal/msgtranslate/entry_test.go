package msgtranslate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustEntry(t *testing.T, raw string) CacheEntry {
	t.Helper()
	e, err := ParseEntry([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestParseEntryRequiresTheCoreFields(t *testing.T) {
	for _, raw := range []string{
		`{"model":"m","prompt_version":"4"}`,
		`{"translation":"x","prompt_version":"4"}`,
		`{"translation":"x","model":"m"}`,
		`{"translation":"x","model":"m","prompt_version":"4","reject_detail":{"check":"c"}}`,
		`{"translation":"x","model":"m","prompt_version":"4","attempt_log":[{"reason":"r"}]}`,
		`{"translation":"x","model":"m","prompt_version":"4","retros":[{"at":"t"}]}`,
	} {
		if _, err := ParseEntry([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if _, err := ParseEntry([]byte(`{"translation":"x","model":"m","prompt_version":"4"}`)); err != nil {
		t.Fatalf("minimal entry rejected: %v", err)
	}
}

func TestLegacyAttemptWithoutTextHasNoTextAndNoChecks(t *testing.T) {
	e := mustEntry(t, `{"translation":"x","model":"m","prompt_version":"4","attempt_log":[{"model":"claude-haiku-5-5"}]}`)
	rec, ok := RecordFromEntry(e, "unused", nil)
	if !ok {
		t.Fatal("done entry must produce a record")
	}
	a := rec.Attempts[0]
	if a.Text != nil || a.HasText || a.Checks != nil {
		t.Fatalf("legacy attempt = %+v", a)
	}
}

func TestDoneRecordComputesLocalChecksFromTheMessageContext(t *testing.T) {
	content := "Hello world, this sentence is long enough to be checked by the heuristics here."
	e := mustEntry(t, `{"translation":"你好，世界。","model":"claude-haiku-5-5","prompt_version":"4","translated_at":"2026-11-21T06:00:00.000Z","source_head":"Hello"}`)
	rec, ok := RecordFromEntry(e, "unused", &MessageContext{ID: "m1", BotID: "b1", ProjectID: "p1", Content: content})
	if !ok {
		t.Fatal("record expected")
	}
	if rec.Status != "done" || rec.At != "2026-11-21T06:00:00.000Z" || *rec.MessageID != "m1" || *rec.ProjectID != "p1" {
		t.Fatalf("record = %+v", rec)
	}
	if rec.Source != content {
		t.Fatalf("source must come from the message content, got %q", rec.Source)
	}
	if rec.LocalChecks == nil {
		t.Fatal("local checks must be computed when source and translation exist")
	}
	if rec.CheckFailed {
		t.Fatal("clean translation must not fail checks")
	}
}

func TestRejectedRecordUsesTheRejectedTranslationAndIsCheckFailed(t *testing.T) {
	e := mustEntry(t, `{"translation":"","model":"m","prompt_version":"4","rejected":"untranslated","rejected_at":"2026-11-21T07:00:00.000Z","rejected_translation":"English leftover","reject_detail":{"check":"untranslated","src_latin":30,"src_cjk":0,"reply_latin":30,"reply_cjk":0,"identical":true,"models":["m"],"attempts":2}}`)
	rec, ok := RecordFromEntry(e, "unused", nil)
	if !ok {
		t.Fatal("rejected entry must produce a record")
	}
	if rec.Status != "rejected" || rec.Translation != "English leftover" || !rec.CheckFailed || !rec.Retried {
		t.Fatalf("record = %+v", rec)
	}
	if rec.RejectDetail == nil || rec.RejectDetail.Attempts != 2 {
		t.Fatalf("reject detail = %+v", rec.RejectDetail)
	}
}

func TestEmptyEntryHasNoRecord(t *testing.T) {
	e := mustEntry(t, `{"translation":"  ","model":"m","prompt_version":"4"}`)
	if _, ok := RecordFromEntry(e, "unused", nil); ok {
		t.Fatal("entry with neither translation nor rejection must not produce a record")
	}
}

func TestRecordTextIsTruncatedByRunes(t *testing.T) {
	long := strings.Repeat("字", recordTextMaxRune+10)
	e := mustEntry(t, `{"translation":"`+long+`","model":"m","prompt_version":"4"}`)
	rec, _ := RecordFromEntry(e, "unused", nil)
	if len([]rune(rec.Translation)) != recordTextMaxRune {
		t.Fatalf("translation runes = %d", len([]rune(rec.Translation)))
	}
}

func TestAtFallsBackToTheFileModificationTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	if err := os.WriteFile(path, []byte(`{"translation":"x","model":"m","prompt_version":"4"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e, ok := LoadEntry(path)
	if !ok {
		t.Fatal("load")
	}
	rec, _ := RecordFromEntry(e, path, nil)
	if len(rec.At) != len("2006-01-02T15:04:05.000Z") || !strings.HasSuffix(rec.At, "Z") {
		t.Fatalf("at = %q", rec.At)
	}
}

func TestCollectSkipsPqAndNonJSONAndBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ok.json", `{"translation":"x","model":"m","prompt_version":"4"}`)
	write("pq-skip.json", `{"translation":"x","model":"m","prompt_version":"4"}`)
	write("note.txt", `{"translation":"x","model":"m","prompt_version":"4"}`)
	write("broken.json", `{"translation":`)
	recs := CollectRecords(dir)
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	if recs[0].Attempts == nil || recs[0].Notes == nil {
		t.Fatal("empty lists must serialize as [] not null")
	}
	if CollectRecords(filepath.Join(dir, "missing")) == nil {
		t.Fatal("missing dir must return an empty list")
	}
}

func TestRecordJSONKeepsNullsAndEmptyArrays(t *testing.T) {
	e := mustEntry(t, `{"translation":"x","model":"m","prompt_version":"4"}`)
	rec, _ := RecordFromEntry(e, "unused", nil)
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"message_id":null`, `"attempts":[]`, `"notes":[]`, `"local_checks":null`, `"reject_detail":null`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

func TestCacheKeyChangesWithIdOrContent(t *testing.T) {
	a := CacheKey("m1", "x")
	if a == CacheKey("m2", "x") || a == CacheKey("m1", "y") || len(a) != 64 {
		t.Fatal("cache key must depend on id and content")
	}
}

func TestCacheEntryReadsRustDefaultsFromDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.json")
	raw := `{"translation":"譯文","model":"","prompt_version":"4","retros":[],"cost_usd":null,"attempt_log":[{"model":"a","jev_prob":null}],"unknown":null,"unknown":true}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	entry, ok := LoadEntry(path)
	if !ok || entry.Model != "" || entry.CostUSD != nil || len(entry.AttemptLog) != 1 || entry.AttemptLog[0].JevProb != nil {
		t.Fatalf("old cache defaults did not survive: %+v", entry)
	}
}

func TestCacheEntryRejectsRustInvalidKnownFields(t *testing.T) {
	const prefix = `{"translation":"譯文","model":"m","prompt_version":"4",`
	for _, tc := range []struct{ name, tail string }{
		{"duplicate cost", `"cost_usd":0.1,"cost_usd":0.2`},
		{"duplicate attempt field", `"attempt_log":[{"model":"a","model":"b"}]`},
		{"duplicate retro field", `"retros":[{"at":"a","at":"b","message_id":"","bot_id":"","project_id":"","model":"m","prompt_version":"4","attempts":[],"low_confidence":false,"local_checks":null,"source":"","translation":""}]`},
		{"null attempts", `"attempt_log":null`},
		{"null retros", `"retros":null`},
		{"required null", `"translation":null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "invalid.json")
			raw := prefix + tc.tail + "}"
			if tc.name == "required null" {
				raw = `{"translation":null,"model":"m","prompt_version":"4"}`
			}
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, ok := LoadEntry(path); ok {
				t.Fatal("invalid Rust cache entry was accepted")
			}
		})
	}
}
