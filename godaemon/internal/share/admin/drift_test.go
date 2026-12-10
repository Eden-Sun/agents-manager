package admin

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	rustRemoteFSSrc     = "../../../../crates/am-share/src/share/remote_fs.rs"
	rustOutboxRemoteSrc = "../../../../crates/am-base/src/outbox_remote.rs"
)

func readRust(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rust source: %v", err)
	}
	return string(raw)
}

var nextItem = regexp.MustCompile(`\n(pub fn |fn |pub const |const |impl |#\[)`)

func rustFnBody(t *testing.T, src, name string) string {
	t.Helper()
	start := strings.Index(src, "pub fn "+name+"(")
	if start < 0 {
		t.Fatalf("pub fn %s not found", name)
	}
	rest := src[start+len("pub fn "+name+"("):]
	if loc := nextItem.FindStringIndex(rest); loc != nil {
		rest = rest[:loc[0]]
	}
	return rest
}

var rawLit = regexp.MustCompile(`(?s)r#"(.*?)"#`)

func rustRawLiterals(t *testing.T, src, name string) []string {
	t.Helper()
	out := []string{}
	for _, m := range rawLit.FindAllStringSubmatch(rustFnBody(t, src, name), -1) {
		out = append(out, m[1])
	}
	return out
}

var placeholder = regexp.MustCompile(`\{([a-z_]+)\}`)

func placeholders(tpl string) []string {
	s := strings.ReplaceAll(strings.ReplaceAll(tpl, "{{", ""), "}}", "")
	set := map[string]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
		set[m[1]] = true
	}
	out := []string{}
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestScriptTemplatesAreTheRustLiteralsVerbatim(t *testing.T) {
	rfs := readRust(t, rustRemoteFSSrc)
	obr := readRust(t, rustOutboxRemoteSrc)
	cases := []struct {
		name string
		got  string
		src  string
		fn   string
		idx  int
		args []string
	}{
		{"common_header", tplCommonHeader, rfs, "script_common_header", 0, []string{"dir_helpers", "file_helpers"}},
		{"resolve_folder", tplResolveFolder, rfs, "resolve_folder_script", 0, []string{"d", "header", "root_rel"}},
		{"create_folder", tplCreateFolder, rfs, "create_folder_script", 0, []string{"header", "name_quoted", "root_quoted"}},
		{"remove_created_folder", tplRemoveCreatedFolder, rfs, "remove_created_folder_script", 0, []string{"base_quoted", "header", "ws_quoted"}},
		{"ensure_inbox", tplEnsureInbox, rfs, "ensure_inbox_script", 0, []string{"header", "ws_quoted"}},
		{"instructions", tplInstructions, rfs, "instructions_script", 0, []string{"header", "ws_quoted"}},
		{"write_private_files", tplWritePrivateFiles, rfs, "write_private_files_script", 0, []string{"dir_quoted", "done_tag", "header", "ver"}},
		{"mark_share_keep", tplMarkShareKeep, rfs, "mark_share_keep_script", 0, []string{"header", "keep_flag", "outbox_quoted"}},
		{"inbox_write", tplInboxWrite, rfs, "inbox_write_script", 0, []string{"data_len", "header", "max_bytes", "max_files", "name_quoted", "race", "ws_quoted"}},
		{"inbox_has_check", tplInboxHasCheck, rfs, "inbox_has_script", 0, []string{"qn"}},
		{"inbox_has", tplInboxHas, rfs, "inbox_has_script", 1, []string{"checks", "header", "ws_quoted"}},
		{"outbox_list", tplOutboxList, rfs, "outbox_list_script", 0, []string{"header", "outbox_quoted"}},
		{"outbox_stream", tplOutboxStream, rfs, "outbox_stream_script", 0, []string{"header", "max", "name_quoted", "outbox_quoted"}},
		{"outbox_read", tplOutboxRead, rfs, "outbox_read_script", 0, []string{"header", "max", "name_quoted", "outbox_quoted"}},
		{"photo_stats", tplPhotoStats, rfs, "photo_stats_script", 0, []string{"fallback_body", "header", "rels_quoted", "ws_quoted"}},
		{"photo_fetch", tplPhotoFetch, rfs, "photo_fetch_script", 0, []string{"each_max", "fallback_body", "header", "rels_quoted", "total_max", "ws_quoted"}},
		{"measure", tplMeasure, rfs, "measure_script_at", 0, []string{"header", "ob_quoted", "race_hook", "ws_quoted"}},
		{"prune_outbox", tplPruneOutbox, rfs, "prune_outbox_script_at", 0, []string{"cap_bytes", "cap_files", "header", "keep_days", "now_expr", "ob_quoted"}},
		{"managed_settings", managedSettingsScript, rfs, "managed_settings_script", 0, nil},
		{"file_identity_helpers", tplFileIdentityHelpers, obr, "file_identity_helpers_with_paths", 0, nil},
		{"directory_identity_helpers", dirIdentityHelpers, obr, "directory_identity_helpers", 0, nil},
	}
	for _, c := range cases {
		lits := rustRawLiterals(t, c.src, c.fn)
		if c.idx >= len(lits) {
			t.Fatalf("%s: rust literal #%d missing", c.name, c.idx)
		}
		if lits[c.idx] != c.got {
			t.Errorf("%s: Go template differs from the Rust literal in %s", c.name, c.fn)
		}
		if c.args != nil && strings.Join(placeholders(c.got), ",") != strings.Join(c.args, ",") {
			t.Errorf("%s: placeholders %v, Go fills %v", c.name, placeholders(c.got), c.args)
		}
	}
}

func TestRustRawLiteralCountsAreCovered(t *testing.T) {
	rfs := readRust(t, rustRemoteFSSrc)
	if n := len(rawLit.FindAllString(rfs, -1)); n != 19 {
		t.Fatalf("remote_fs.rs now has %d raw literals (was 19): port the new script", n)
	}
}

func TestPhotoFallbackMatchesTheRustEscapedString(t *testing.T) {
	rfs := readRust(t, rustRemoteFSSrc)
	for _, c := range []struct{ fn, tag, line string }{{"photo_stats_script", "STAT", `NONE`}, {"photo_fetch_script", "PHOTO", `ERR\tnot_found`}} {
		body := rustFnBody(t, rfs, c.fn)
		wantPayload := `"payload=$(printf '%d\\t` + strings.ReplaceAll(c.line, `\t`, `\\t`) + `' \"{idx}\")\n\`
		wantPrint := `printf '` + c.tag + ` %d\\n%s\\n' \"$len\" \"$payload\"\n"`
		if !strings.Contains(body, wantPayload) || !strings.Contains(body, wantPrint) || !strings.Contains(body, `len=$(printf '%s' \"$payload\" | wc -c | tr -d ' ')\n\`) {
			t.Fatalf("%s: fallback body drifted from the Go port", c.fn)
		}
	}
	got := photoFallback(2, "STAT", "NONE")
	want := "payload=$(printf '%d\\tNONE' \"0\")\nlen=$(printf '%s' \"$payload\" | wc -c | tr -d ' ')\nprintf 'STAT %d\\n%s\\n' \"$len\" \"$payload\"\n" +
		"payload=$(printf '%d\\tNONE' \"1\")\nlen=$(printf '%s' \"$payload\" | wc -c | tr -d ' ')\nprintf 'STAT %d\\n%s\\n' \"$len\" \"$payload\"\n"
	if got != want {
		t.Fatalf("fallback:\n%s", got)
	}
}

func TestRustFormatterHandlesBracesAndRefusesUnknownNames(t *testing.T) {
	if got := rustFormat("a{{b}} {x}", map[string]string{"x": "{y}"}); got != "a{b} {y}" {
		t.Fatal(got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("missing argument must panic")
		}
	}()
	rustFormat("{nope}", nil)
}

func TestRemoteOutboxDirMatchesRust(t *testing.T) {
	for _, c := range []struct {
		home, inst string
		has        bool
		bot, want  string
		ok         bool
	}{
		{"/home/u", "", false, "B1", "/home/u/.config/agents-manager/outbox/B1", true},
		{"/home//u/", "dev", true, "B1", "/home/u/.config/agents-manager/instances/dev/outbox/B1", true},
		{"/", "", false, "B1", "/.config/agents-manager/outbox/B1", true},
		{"/home/../etc", "", false, "B1", "", false},
		{"relative", "", false, "B1", "", false},
		{"/home/u", "", false, "B-1", "", false},
		{"/home/u", "", false, "", "", false},
		{"/home/u\n", "", false, "B1", "", false},
	} {
		got, ok := RemoteOutboxDir(c.home, c.inst, c.has, c.bot)
		if got != c.want || ok != c.ok {
			t.Errorf("%+v: %q %v", c, got, ok)
		}
	}
}

func TestRustFileNameOfWorkspace(t *testing.T) {
	for in, want := range map[string]string{"/a/b": "b", "/a/b/": "b", "/a/b/.": "b", "/a/..": "", "/": "", "": "", "./x": "x", ".": ""} {
		if got := rustFileName(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}
