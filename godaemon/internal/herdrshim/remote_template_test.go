package herdrshim

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type rustRemoteSyncTemplates struct {
	prologue []string
	heredoc  string
	loop     string
}

func extractRustRemoteSyncTemplates(t *testing.T) rustRemoteSyncTemplates {
	t.Helper()
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return rustRemoteSyncTemplates{
		prologue: []string{read("remote_sync_prologue.txt")},
		heredoc:  read("remote_sync_heredoc.txt"),
		loop:     read("remote_sync_loop.txt"),
	}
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
