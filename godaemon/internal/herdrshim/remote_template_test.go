package herdrshim

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const rustShimRefreshSource = "../../../crates/am-base/src/shim_refresh.rs"

var (
	rustPushLiteralRE = regexp.MustCompile(`s\.push_str\("((?:[^"\\]|\\.)*)"\);`)
	rustFormatLitRE   = regexp.MustCompile(`format!\(\s*"((?:[^"\\]|\\.)*)"`)
	rustRawLiteralRE  = regexp.MustCompile(`(?s)format!\(\s*r#"(.*?)"#`)
)

func rustRemoteSyncSection(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(rustShimRefreshSource)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	start := strings.Index(s, "pub fn remote_sync_script(")
	end := strings.Index(s, "/// 讀 [`remote_sync_script`]")
	if start < 0 || end < start {
		t.Fatal("remote_sync_script not found in shim_refresh.rs")
	}
	return s[start:end]
}

func rustStringValue(t *testing.T, lit string) string {
	t.Helper()
	v, err := strconv.Unquote(`"` + lit + `"`)
	if err != nil {
		t.Fatalf("rust string literal %q: %v", lit, err)
	}
	return v
}

type rustRemoteSyncTemplates struct {
	prologue []string
	heredoc  string
	loop     string
}

func extractRustRemoteSyncTemplates(t *testing.T) rustRemoteSyncTemplates {
	t.Helper()
	sec := rustRemoteSyncSection(t)
	var out rustRemoteSyncTemplates
	for _, m := range rustPushLiteralRE.FindAllStringSubmatch(sec, -1) {
		out.prologue = append(out.prologue, rustStringValue(t, m[1]))
	}
	fmts := rustFormatLitRE.FindAllStringSubmatch(sec, -1)
	if len(fmts) != 2 {
		t.Fatalf("shim_refresh.rs remote_sync_script has %d format! string literals, want 2 (heredoc and length check)", len(fmts))
	}
	out.heredoc = rustStringValue(t, fmts[0][1])
	if !strings.Contains(out.heredoc, "AM_SHIM_EOF_{name}") {
		t.Fatalf("first format! literal is not the heredoc: %q", out.heredoc)
	}
	out.heredoc += rustStringValue(t, fmts[1][1])
	raw := rustRawLiteralRE.FindStringSubmatch(sec)
	if raw == nil {
		t.Fatal("loop raw string not found in shim_refresh.rs remote_sync_script")
	}
	out.loop = raw[1]
	return out
}

func unescapeRustBraces(s string) string {
	return strings.NewReplacer("{{", "{", "}}", "}").Replace(s)
}

func expectedRustRemoteSync(t *testing.T, table []Shim, botDirs, names []string, createMissing bool) string {
	t.Helper()
	tpl := extractRustRemoteSyncTemplates(t)
	var b strings.Builder
	for _, p := range tpl.prologue {
		b.WriteString(p)
	}
	heredoc := strings.NewReplacer("{{", "{", "}}", "}")
	for _, sh := range table {
		if !contains(names, sh.Name) {
			continue
		}
		b.WriteString(strings.NewReplacer(
			"{name}", sh.Name,
			"{content}", sh.Content,
			"{len}", strconv.Itoa(len(sh.Content)),
		).Replace(heredoc.Replace(tpl.heredoc)))
	}
	quoted := make([]string, 0, len(botDirs))
	for _, d := range botDirs {
		quoted = append(quoted, hosts.SHQuote(d))
	}
	list := make([]string, 0, len(names))
	for _, sh := range table {
		if contains(names, sh.Name) {
			list = append(list, sh.Name)
		}
	}
	create := ""
	if createMissing {
		create = "1"
	}
	b.WriteString(strings.NewReplacer(
		"{dirs}", strings.Join(quoted, " "),
		"{create}", create,
		"{list}", strings.Join(list, " "),
	).Replace(unescapeRustBraces(tpl.loop)))
	return b.String()
}

func TestRemoteSyncScriptMatchesRustSourceTemplates(t *testing.T) {
	cases := []struct {
		name   string
		dirs   []string
		names  []string
		create bool
	}{
		{"create", []string{"/D/bot1", "/D/bot 2"}, []string{NameHerdr, NameAgm}, true},
		{"nocreate", []string{"/D/bot1"}, []string{NameHerdr, NameAgm}, false},
		{"herdr only", []string{"/D/bot1"}, []string{NameHerdr}, false},
		{"agm only", []string{"/D/bot1"}, []string{NameAgm}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := RemoteSyncScript(c.dirs, c.names, c.create)
			if err != nil {
				t.Fatal(err)
			}
			want := expectedRustRemoteSync(t, Shims(), c.dirs, c.names, c.create)
			if got != want {
				t.Fatalf("remote sync script drifted from crates/am-base/src/shim_refresh.rs remote_sync_script (len %d vs %d)", len(got), len(want))
			}
		})
	}
}
