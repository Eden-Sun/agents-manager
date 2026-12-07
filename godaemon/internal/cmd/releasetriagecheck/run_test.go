package releasetriagecheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fakeDeps(l *fakeLedger) Deps {
	return Deps{
		DBPath:         func() (string, error) { return "unused", nil },
		OpenLedger:     func(string) (Ledger, error) { return l, nil },
		LocalInstalled: func(string) (string, error) { return "", errNotWired },
		Now:            time.Now,
	}
}

var errNotWired = errors.New("not wired")

func TestRunReadsAFeedFileAndAPrivateDB(t *testing.T) {
	dir := t.TempDir()
	feed := filepath.Join(dir, "CHANGELOG.md")
	if err := os.WriteFile(feed, []byte(fixture(t, "claude_2.1.276-278.md")), 0o600); err != nil {
		t.Fatal(err)
	}
	l := newFakeLedger()
	d := fakeDeps(l)
	var out, errb bytes.Buffer
	code := runWith(d, []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278", "--installed", "2.1.276", "--db", filepath.Join(dir, "t.sqlite3")}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var first CheckReport
	if err := json.Unmarshal(out.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.From != "2.1.276" || len(first.Pending) != 0 {
		t.Fatalf("first run: %+v", first)
	}
	out.Reset()
	code = runWith(d, []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278", "--since", "2.1.276", "--db", filepath.Join(dir, "t.sqlite3")}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var backfill CheckReport
	if err := json.Unmarshal(out.Bytes(), &backfill); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(versionsOf(backfill), []string{"2.1.277", "2.1.278"}) {
		t.Fatalf("backfill pending = %v", versionsOf(backfill))
	}
	if !l.closed {
		t.Fatal("ledger must be closed")
	}
}

func TestRunOutputKeysMatchTheRustContract(t *testing.T) {
	dir := t.TempDir()
	feed := filepath.Join(dir, "CHANGELOG.md")
	if err := os.WriteFile(feed, []byte(fixture(t, "claude_2.1.276-278.md")), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	runWith(fakeDeps(newFakeLedger()), []string{"--kind", "claude", "--feed-file", feed, "--since", "2.1.275", "--to", "2.1.278"}, &out, &errb)
	var generic map[string]any
	if err := json.Unmarshal(out.Bytes(), &generic); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for k := range generic {
		keys = append(keys, k)
	}
	if len(keys) != 4 {
		t.Fatalf("top-level keys = %v", keys)
	}
	pending := generic["pending"].([]any)
	first := pending[0].(map[string]any)
	for _, k := range []string{"version", "kept", "unmatched", "dropped_count"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("pending entry missing %s", k)
		}
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Fatal("output must end with a newline like println!")
	}
}

func TestRunErrorsPrintTheErrorJSONAndExitOne(t *testing.T) {
	var out, errb bytes.Buffer
	code := runWith(fakeDeps(newFakeLedger()), []string{"--kind", "claude"}, &out, &errb)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(out.String(), `{"error":"線上分診必須先提供上游已偵測的目標版本"}`) {
		t.Fatalf("stdout = %q", out.String())
	}
	if !strings.Contains(errb.String(), "release-triage-check: ") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestRunUsageErrorsExitTwo(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runWith(fakeDeps(newFakeLedger()), []string{"--to", "2.1.278"}, &out, &errb); code != 2 {
		t.Fatalf("missing --kind: exit %d, want 2", code)
	}
	if code := runWith(fakeDeps(newFakeLedger()), []string{"--kind", "claude", "stray"}, &out, &errb); code != 2 {
		t.Fatalf("stray argument: exit %d, want 2", code)
	}
}

func TestRunRefusesOnlineFetchUntilItIsWired(t *testing.T) {
	var out, errb bytes.Buffer
	code := runWith(fakeDeps(newFakeLedger()), []string{"--kind", "claude", "--to", "2.1.278"}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "線上抓取尚未接上") {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
}

func TestDefaultLedgerRefusesToWrite(t *testing.T) {
	dir := t.TempDir()
	feed := filepath.Join(dir, "CHANGELOG.md")
	if err := os.WriteFile(feed, []byte(fixture(t, "claude_2.1.276-278.md")), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := runWith(DefaultDeps(), []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278", "--installed", "2.1.276", "--db", filepath.Join(dir, "t.sqlite3")}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "帳本寫入後端尚未接上") {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
}
