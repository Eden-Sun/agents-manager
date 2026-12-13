package quota

import (
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func TestSHQuoteCases(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "cc0", "/home/u/.claude", "it's", "a b", "$x", "'"} {
		if got, want := hosts.SHQuote(s), "'"+strings.ReplaceAll(s, "'", `'\''`)+"'"; got != want {
			t.Fatalf("SHQuote(%q) = %q, want %q", s, got, want)
		}
	}
}

func batchFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/claude_login_expiry_batch_script.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const batchPythonEnd = "exit 0\nfi\n"

func splitBatchBody(t *testing.T, body string) (python, shell string) {
	t.Helper()
	at := strings.Index(body, batchPythonEnd)
	if at < 0 {
		t.Fatalf("batch body has no python block end: %q", body)
	}
	cut := at + len(batchPythonEnd)
	return body[:cut], body[cut:]
}

func dedentedLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		out = append(out, strings.TrimLeft(line, " \t"))
	}
	return out
}

func TestRemoteBatchScriptMatchesTheFixtureExceptThePythonIndentation(t *testing.T) {
	t.Parallel()
	fixtureBody := batchFixture(t)
	if !strings.HasPrefix(fixtureBody, "if command -v python3") || !strings.HasSuffix(fixtureBody, "done\n") {
		t.Fatalf("decoded body has the wrong ends: %q … %q", fixtureBody[:40], fixtureBody[len(fixtureBody)-20:])
	}
	fixturePy, fixtureSh := splitBatchBody(t, fixtureBody)
	cases := []struct {
		name  string
		force bool
		accts []acctCase
	}{
		{"mixed", false, []acctCase{{"cc0", "/home/u/.claude", "100"}, {"cc1", "/home/u/.claude-1", ""}}},
		{"force", true, []acctCase{{"cc0", "/home/u/.claude", "100"}, {"cc1", "/home/u/.claude-1", ""}}},
		{"quoting", false, []acctCase{{"cc-2", "/x/it's here", ""}, {"cc0", "/y:z@+", "5"}}},
		{"empty", false, nil},
	}
	for _, c := range cases {
		dirs := map[string]string{}
		prev := map[string]AccountCredCache{}
		var header strings.Builder
		header.WriteString("set --")
		for _, a := range c.accts {
			dirs[a.name] = a.dir
			if a.mtime != "" {
				m := a.mtime
				prev[a.name] = AccountCredCache{Mtime: &m}
			}
		}
		for _, a := range sortedAccts(c.accts) {
			prevMt := ""
			if !c.force && a.mtime != "" {
				prevMt = a.mtime
			}
			header.WriteString(" " + hosts.SHQuote(a.name) + " " + hosts.SHQuote(a.dir) + " " + hosts.SHQuote(prevMt))
		}
		header.WriteString("\n")
		got := BuildRemoteBatchScript(dirs, prev, c.force)
		if !strings.HasPrefix(got, header.String()) {
			t.Fatalf("%s: header differs from the fixture\n got: %q\nwant prefix: %q", c.name, got, header.String())
		}
		goBody := got[header.Len():]
		if !strings.HasPrefix(goBody, remoteBatchDarwinGuard) {
			t.Fatalf("%s: the script does not start with the darwin guard", c.name)
		}
		goPy, goSh := splitBatchBody(t, strings.TrimPrefix(goBody, remoteBatchDarwinGuard))
		if goSh != fixtureSh {
			t.Fatalf("%s: shell part differs from the fixture\n got: %q\nwant: %q", c.name, goSh, fixtureSh)
		}
		if !reflect.DeepEqual(dedentedLines(goPy), dedentedLines(fixturePy)) {
			t.Fatalf("%s: python part is not the fixture program with indentation fixed:\n got: %q\nfixture: %q", c.name, goPy, fixturePy)
		}
	}
}

func sortedAccts(accts []acctCase) []acctCase {
	out := append([]acctCase(nil), accts...)
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

type acctCase struct{ name, dir, mtime string }
