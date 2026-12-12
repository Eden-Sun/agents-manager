package quota

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	rustLoginExpirySrc = "../../../../daemon/src/runners/claude_login_expiry.rs"
	rustHostsSrc       = "../../../../crates/am-base/src/hosts.rs"
)

var (
	errRustLitUnterminated = errors.New("rust string literal is not terminated")
	errRustLitEscape       = errors.New("rust string literal uses an escape this decoder does not know")
)

func readRustSource(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rust source %s: %v", path, err)
	}
	return string(raw)
}

func isRustWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func decodeRustStringLiteral(src string, start int) (string, error) {
	var b strings.Builder
	for i := start; i < len(src); i++ {
		switch c := src[i]; c {
		case '"':
			return b.String(), nil
		case '\\':
			i++
			if i >= len(src) {
				return "", errRustLitUnterminated
			}
			switch e := src[i]; e {
			case '\n', '\r':
				for i+1 < len(src) && isRustWhitespace(src[i+1]) {
					i++
				}
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '0':
				b.WriteByte(0)
			case '\\', '\'', '"':
				b.WriteByte(e)
			default:
				return "", fmt.Errorf("%w: \\%c", errRustLitEscape, e)
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", errRustLitUnterminated
}

func rustBatchScriptBody(t *testing.T) string {
	t.Helper()
	src := readRustSource(t, rustLoginExpirySrc)
	fn := regexp.MustCompile(`(?s)fn build_remote_batch_script\(.*?\n\}\n`).FindString(src)
	if fn == "" {
		t.Fatal("build_remote_batch_script not found in the rust source")
	}
	for _, shape := range []string{`String::from("set --")`, "script.push('\\n');"} {
		if !strings.Contains(fn, shape) {
			t.Fatalf("build_remote_batch_script changed shape: %q is gone", shape)
		}
	}
	marker := "script.push('\\n');"
	at := strings.Index(fn, marker)
	if at < 0 {
		t.Fatal("line-break marker not found")
	}
	q := strings.Index(fn[at:], "\"")
	if q < 0 {
		t.Fatal("literal not found after the line break")
	}
	body, err := decodeRustStringLiteral(fn, at+q+1)
	if err != nil {
		t.Fatalf("decode literal: %v", err)
	}
	return body
}

func rustShQuoteBody(t *testing.T) string {
	t.Helper()
	src := readRustSource(t, rustHostsSrc)
	m := regexp.MustCompile(`(?s)pub fn sh_quote\(s: &str\) -> String \{\n\s*(.*?)\n\}`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("sh_quote not found in am-base hosts.rs")
	}
	return m[1]
}

func TestShQuoteIsTheRustBodyVerbatim(t *testing.T) {
	t.Parallel()
	const want = `format!("'{}'", s.replace('\'', "'\\''"))`
	if got := rustShQuoteBody(t); got != want {
		t.Fatalf("rust sh_quote body changed:\n got: %s\nwant: %s", got, want)
	}
	for _, s := range []string{"", "cc0", "/home/u/.claude", "it's", "a b", "$x", "'"} {
		if got, want := hosts.SHQuote(s), "'"+strings.ReplaceAll(s, "'", `'\''`)+"'"; got != want {
			t.Fatalf("SHQuote(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestDecodeRustStringLiteralFollowsRustRules(t *testing.T) {
	t.Parallel()
	src := "\"a\\\n    b\\nc \\\"q\\\" \\\\ \\t\\' \\0\""
	got, err := decodeRustStringLiteral(src, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ab\nc \"q\" \\ \t' \x00"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if _, err := decodeRustStringLiteral("\"x\\q\"", 1); !errors.Is(err, errRustLitEscape) {
		t.Fatalf("unknown escape must be refused, got %v", err)
	}
	if _, err := decodeRustStringLiteral("\"unterminated", 1); !errors.Is(err, errRustLitUnterminated) {
		t.Fatalf("unterminated must be refused, got %v", err)
	}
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

func TestRemoteBatchScriptMatchesTheRustSourceExceptThePythonIndentation(t *testing.T) {
	t.Parallel()
	rustBody := rustBatchScriptBody(t)
	if !strings.HasPrefix(rustBody, "if command -v python3") || !strings.HasSuffix(rustBody, "done\n") {
		t.Fatalf("decoded body has the wrong ends: %q … %q", rustBody[:40], rustBody[len(rustBody)-20:])
	}
	rustPy, rustSh := splitBatchBody(t, rustBody)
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
			t.Fatalf("%s: header differs from the rust source\n got: %q\nwant prefix: %q", c.name, got, header.String())
		}
		goBody := got[header.Len():]
		if !strings.HasPrefix(goBody, remoteBatchDarwinGuard) {
			t.Fatalf("%s: the script does not start with the darwin guard", c.name)
		}
		goPy, goSh := splitBatchBody(t, strings.TrimPrefix(goBody, remoteBatchDarwinGuard))
		if goSh != rustSh {
			t.Fatalf("%s: shell part differs from the rust source\n got: %q\nwant: %q", c.name, goSh, rustSh)
		}
		if !reflect.DeepEqual(dedentedLines(goPy), dedentedLines(rustPy)) {
			t.Fatalf("%s: python part is not the rust program with indentation fixed:\n got: %q\nrust: %q", c.name, goPy, rustPy)
		}
	}
}

func sortedAccts(accts []acctCase) []acctCase {
	out := append([]acctCase(nil), accts...)
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

type acctCase struct{ name, dir, mtime string }
