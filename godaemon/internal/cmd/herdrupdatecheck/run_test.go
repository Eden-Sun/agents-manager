package herdrupdatecheck

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
)

func writeChangelog(t *testing.T, md string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(p, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestRunNoUpdatePrintsCompactSortedJSON(t *testing.T) {
	code, out, errs := runCLI("--installed", "0.9.0", "--latest", "0.9.0", "--changelog-file", writeChangelog(t, mdClaude))
	if code != 0 || errs != "" {
		t.Fatalf("code=%d stderr=%q", code, errs)
	}
	want := `{"brief":null,"has_update":false,"installed_version":"0.9.0","latest_version":"0.9.0","should_notify":false}` + "\n"
	if out != want {
		t.Fatalf("stdout = %q\nwant     %q", out, want)
	}
}

func TestRunNewVersionNotifiesWithBrief(t *testing.T) {
	code, out, _ := runCLI("--installed", "0.8.2", "--latest", "0.9.0", "--changelog-file", writeChangelog(t, mdClaude), "--last-notified", "0.8.9")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	var got struct {
		Brief        *string `json:"brief"`
		HasUpdate    bool    `json:"has_update"`
		ShouldNotify bool    `json:"should_notify"`
		Installed    string  `json:"installed_version"`
		Latest       string  `json:"latest_version"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout 不是 JSON：%v\n%s", err, out)
	}
	if !got.HasUpdate || !got.ShouldNotify || got.Installed != "0.8.2" || got.Latest != "0.9.0" {
		t.Fatalf("got = %+v", got)
	}
	if got.Brief == nil || !strings.Contains(*got.Brief, "agent prompt 確實送出才回成功") {
		t.Fatalf("brief = %v", got.Brief)
	}
}

func TestRunAlreadyNotifiedVersionIsDeduped(t *testing.T) {
	code, out, _ := runCLI("--installed", "0.8.2", "--latest", "0.9.0", "--changelog-file", writeChangelog(t, mdClaude), "--last-notified", "0.9.0")
	if code != 0 || !strings.Contains(out, `"should_notify":false`) || !strings.Contains(out, `"brief":null`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestRunEmptyLastNotifiedIsNotAbsent(t *testing.T) {
	code, out, _ := runCLI("--installed", "0.8.2", "--latest", "0.9.0", "--changelog-file", writeChangelog(t, mdClaude), "--last-notified=")
	if code != 0 || !strings.Contains(out, `"should_notify":true`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestRunUnparsableVersionExits2WithMessage(t *testing.T) {
	code, out, errs := runCLI("--installed", "", "--latest", "0.9.0", "--changelog-file", writeChangelog(t, mdClaude))
	if code != 2 || out != "" || !strings.Contains(errs, "看不懂版本號") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errs)
	}
}

func TestRunUnreadableChangelogExits2(t *testing.T) {
	code, out, errs := runCLI("--installed", "0.8.2", "--latest", "0.9.0", "--changelog-file", filepath.Join(t.TempDir(), "missing.md"))
	if code != 2 || out != "" || !strings.Contains(errs, "讀不了") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errs)
	}
}

func TestRunInvalidUTF8ChangelogExits2(t *testing.T) {
	code, _, errs := runCLI("--installed", "0.8.2", "--latest", "0.9.0", "--changelog-file", writeChangelog(t, "## 0.9.0\n\xff\n"))
	if code != 2 || !strings.Contains(errs, "讀不了") {
		t.Fatalf("code=%d stderr=%q", code, errs)
	}
}

func TestRunMissingRequiredFlagExits2(t *testing.T) {
	for _, args := range [][]string{
		{"--latest", "0.9.0", "--changelog-file", "x"},
		{"--installed", "0.9.0", "--changelog-file", "x"},
		{"--installed", "0.9.0", "--latest", "0.9.0"},
	} {
		if code, out, _ := runCLI(args...); code != 2 || out != "" {
			t.Fatalf("args %v: code=%d out=%q", args, code, out)
		}
	}
}

func TestRunRejectsUnknownAndPositionalArgs(t *testing.T) {
	p := writeChangelog(t, mdClaude)
	if code, _, _ := runCLI("--installed", "0.9.0", "--latest", "0.9.0", "--changelog-file", p, "--bogus"); code != 2 {
		t.Fatalf("unknown flag code=%d", code)
	}
	if code, _, _ := runCLI("--installed", "0.9.0", "--latest", "0.9.0", "--changelog-file", p, "extra"); code != 2 {
		t.Fatalf("positional code=%d", code)
	}
}

func TestRegisteredAsSubcommand(t *testing.T) {
	if _, ok := cli.Lookup("herdr-update-check"); !ok {
		t.Fatal("herdr-update-check 未向 internal/cli 登記")
	}
}
