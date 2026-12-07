package releasetriagecheck

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func deps(l *fakeLedger, h HTTPClient, sh Runner) Deps {
	return Deps{
		DBPath:     func() (string, error) { return "unused", nil },
		OpenLedger: func(string) (Ledger, error) { return l, nil },
		HTTP:       h,
		Source:     officialFeedSource(),
		Shell:      sh,
		Delays:     fastDelays,
		Now:        time.Now,
	}
}

func writeFeed(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	feed := filepath.Join(dir, "CHANGELOG.md")
	if err := os.WriteFile(feed, []byte(fixture(t, name)), 0o600); err != nil {
		t.Fatal(err)
	}
	return feed
}

func TestRunReadsAFeedFileAndAPrivateDB(t *testing.T) {
	feed := writeFeed(t, "claude_2.1.276-278.md")
	l := newFakeLedger()
	d := deps(l, newFakeHTTP(nil), &fakeRunner{})
	db := filepath.Join(t.TempDir(), "t.sqlite3")
	var out, errb bytes.Buffer
	if code := runWith(d, []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278", "--installed", "2.1.276", "--db", db}, &out, &errb); code != 0 {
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
	if code := runWith(d, []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278", "--since", "2.1.276", "--db", db}, &out, &errb); code != 0 {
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
	feed := writeFeed(t, "claude_2.1.276-278.md")
	var out, errb bytes.Buffer
	runWith(deps(newFakeLedger(), newFakeHTTP(nil), &fakeRunner{}), []string{"--kind", "claude", "--feed-file", feed, "--since", "2.1.275", "--to", "2.1.278"}, &out, &errb)
	var generic map[string]any
	if err := json.Unmarshal(out.Bytes(), &generic); err != nil {
		t.Fatal(err)
	}
	if len(generic) != 4 {
		t.Fatalf("top-level keys = %v", generic)
	}
	first := generic["pending"].([]any)[0].(map[string]any)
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
	h := newFakeHTTP(map[string]route{npmClaudeLatestURL: {status: 404}})
	var out, errb bytes.Buffer
	if code := runWith(deps(newFakeLedger(), h, &fakeRunner{}), []string{"--kind", "claude"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(out.String(), `{"error":"claude 上游版本回 HTTP 404"}`) {
		t.Fatalf("stdout = %q", out.String())
	}
	if !strings.Contains(errb.String(), "release-triage-check: ") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestRunUsageErrorsExitTwo(t *testing.T) {
	var out, errb bytes.Buffer
	d := deps(newFakeLedger(), newFakeHTTP(nil), &fakeRunner{})
	if code := runWith(d, []string{"--to", "2.1.278"}, &out, &errb); code != 2 {
		t.Fatalf("missing --kind: exit %d, want 2", code)
	}
	if code := runWith(d, []string{"--kind", "claude", "stray"}, &out, &errb); code != 2 {
		t.Fatalf("stray argument: exit %d, want 2", code)
	}
}

func TestRunWithoutToOrFeedResolvesTheLatestOnlineVersion(t *testing.T) {
	h := newFakeHTTP(map[string]route{
		npmClaudeLatestURL: ok(`{"version":"2.1.278"}`),
		claudeChangelogURL: ok(fixture(t, "claude_2.1.276-278.md")),
	})
	l := newFakeLedger()
	var out, errb bytes.Buffer
	code := runWith(deps(l, h, &fakeRunner{}), []string{"--kind", "claude", "--since", "2.1.276"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var r CheckReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.To != "2.1.278" || !reflect.DeepEqual(versionsOf(r), []string{"2.1.277", "2.1.278"}) {
		t.Fatalf("report %+v", r)
	}
	if len(h.seen) != 2 || h.seen[0] != npmClaudeLatestURL || h.seen[1] != claudeChangelogURL {
		t.Fatalf("seen = %v", h.seen)
	}
}

func TestRunWithoutInstalledProbesTheShellForTheBaseline(t *testing.T) {
	h := newFakeHTTP(map[string]route{claudeChangelogURL: ok(fixture(t, "claude_2.1.276-278.md"))})
	sh := &fakeRunner{out: "AM_VER=2.1.276 (Claude Code)\n"}
	l := newFakeLedger()
	var out, errb bytes.Buffer
	code := runWith(deps(l, h, sh), []string{"--kind", "claude", "--to", "2.1.278"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if sh.calls != 1 {
		t.Fatalf("shell probes = %d, want 1", sh.calls)
	}
	if row := l.get("claude", "2.1.276"); row == nil || row.Status != StatusEmpty {
		t.Fatalf("baseline not recorded: %+v", row)
	}
}

func TestRunDoesNotProbeTheShellWhenTheLedgerHasAMax(t *testing.T) {
	h := newFakeHTTP(map[string]route{claudeChangelogURL: ok(fixture(t, "claude_2.1.276-278.md"))})
	sh := &fakeRunner{}
	l := newFakeLedger()
	if err := l.InsertBaseline("claude", "2.1.276"); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := runWith(deps(l, h, sh), []string{"--kind", "claude", "--to", "2.1.278"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if sh.calls != 0 {
		t.Fatalf("shell probed %d times", sh.calls)
	}
}

func TestRunOnlineFeedUsesTheOfficialSourcesOnly(t *testing.T) {
	h := newFakeHTTP(map[string]route{agyChangelogURL: ok(fixture(t, "agy_1.4.4-1.4.6.md"))})
	var out, errb bytes.Buffer
	runWith(deps(newFakeLedger(), h, &fakeRunner{}), []string{"--kind", "agy", "--to", "1.4.6", "--installed", "1.4.4"}, &out, &errb)
	for _, u := range h.seen {
		if !isOfficialFeedURL(u) {
			t.Fatalf("non-official url requested: %s", u)
		}
	}
	if len(h.seen) == 0 {
		t.Fatal("no request made")
	}
}

func TestDefaultLedgerRefusesToWriteUntilP3(t *testing.T) {
	feed := writeFeed(t, "claude_2.1.276-278.md")
	var out, errb bytes.Buffer
	code := runWith(DefaultDeps(), []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278", "--installed", "2.1.276", "--db", filepath.Join(t.TempDir(), "t.sqlite3")}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "P3 前不支援寫入") {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
}
