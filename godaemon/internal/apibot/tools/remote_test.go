//go:build unix

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const testRoot = "/Users/u/proj"

func decodeInput(t *testing.T, raw string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var in map[string]any
	if err := dec.Decode(&in); err != nil {
		t.Fatal(err)
	}
	return in
}

func newTestRemote(t *testing.T, root string, port ports.HostExecPort, connected bool) *Remote {
	t.Helper()
	r, err := NewRemote(RemoteConfig{
		Host:      "h1",
		Fence:     ports.HostFence{HostID: "h1", Generation: 1},
		Root:      root,
		Limits:    Limits{Timeout: 5 * time.Second, OutputBytes: 4096},
		Exec:      port,
		Connected: func() bool { return connected },
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func runSh(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("script must always exit 0: %v", err)
	}
	return out.String()
}

func runShWithStdin(t *testing.T, script, data string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Stdin = strings.NewReader(data)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestResolvePathKeepsEditsInsideTheProject(t *testing.T) {
	ok := map[string]string{
		"src/a.rs":               "src/a.rs",
		"./src//a.rs":            "src/a.rs",
		"/Users/u/proj/src/a.rs": "src/a.rs",
		"/Users/u/proj":          "",
		"/workspace/src/a.rs":    "src/a.rs",
		"/workspace":             "",
	}
	for given, want := range ok {
		got, err := resolvePath(testRoot, given)
		if err != nil || got != want {
			t.Fatalf("resolvePath(%q) = %q, %v; want %q", given, got, err, want)
		}
	}
	for _, bad := range []string{"../x", "src/../../x", "/workspace/../etc/passwd", "/Users/u/proj/../other/x", "/etc/passwd", "/Users/u/proj2/x", "/Users/u", "~/other", "", "a\x00b"} {
		if _, err := resolvePath(testRoot, bad); err == nil {
			t.Fatalf("resolvePath(%q) must be rejected", bad)
		}
	}
	if got, err := resolvePath("~/proj", "~/proj/a"); err != nil || got != "a" {
		t.Fatalf("home root: %q, %v", got, err)
	}
	if _, err := resolvePath("~/proj", "~/proj2/a"); err == nil {
		t.Fatal("~/proj2 must not match the ~/proj root")
	}
}

func TestRootMustBeAbsoluteAndTrailingSlashIsDropped(t *testing.T) {
	for in, want := range map[string]string{"/Users/u/proj/": "/Users/u/proj", "~/proj": "~/proj", "/": "/"} {
		got, err := normalizeRoot(in)
		if err != nil || got != want {
			t.Fatalf("normalizeRoot(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"proj", "", "/a\x00"} {
		if _, err := normalizeRoot(bad); err == nil {
			t.Fatalf("normalizeRoot(%q) must fail", bad)
		}
	}
}

func TestShellPathQuotesDataAndExpandsOnlyALeadingTilde(t *testing.T) {
	cases := map[string]string{
		"/a b/$(x)": `'/a b/$(x)'`,
		"~":         `"$HOME"`,
		"~/my proj": `"$HOME"'/my proj'`,
		"it's":      `'it'\''s'`,
	}
	for in, want := range cases {
		if got := shellPath(in); got != want {
			t.Fatalf("shellPath(%q) = %s; want %s", in, got, want)
		}
	}
	if got := joinRoot("/", "a"); got != "/a" {
		t.Fatalf("joinRoot(/,a) = %s", got)
	}
	if got := joinRoot(testRoot, ""); got != testRoot {
		t.Fatalf("joinRoot(root,\"\") = %s", got)
	}
}

func TestBashReplyParsesExitCodeAndIgnoresSpoofedMarkers(t *testing.T) {
	m := "__AM_API_EXIT_X__"
	cases := []struct {
		out  string
		body string
		code int
	}{
		{"hello\n\n" + m + "0\n", "hello\n", 0},
		{"\n" + m + "7\n", "", 7},
		{"a\nb\n\n" + m + "1\n", "a\nb\n", 1},
		{"a\n" + m + "1\n", "a", 1},
		{m + "9\nx\n" + m + "0\n", m + "9\nx", 0},
	}
	for _, c := range cases {
		body, code, err := parseBashReply(c.out, m, 100)
		if err != nil || body != c.body || code != c.code {
			t.Fatalf("parseBashReply(%q) = %q, %d, %v; want %q, %d", c.out, body, code, err, c.body, c.code)
		}
	}
	if _, _, err := parseBashReply("no marker", m, 100); err == nil {
		t.Fatal("missing marker must fail")
	}
	if _, _, err := parseBashReply("x\n"+m+"abc\n", m, 100); err == nil {
		t.Fatal("non-numeric exit status must fail")
	}
	if _, _, err := parseBashReply("x\n"+m+"99999999999\n", m, 100); err == nil {
		t.Fatal("exit status beyond i32 must fail")
	}
}

func TestBashReplyTruncatesOnACharBoundary(t *testing.T) {
	m := "__M__"
	body, code, err := parseBashReply(strings.Repeat("字", 10)+"\n"+m+"0\n", m, 7)
	if err != nil || code != 0 {
		t.Fatalf("parse: %d, %v", code, err)
	}
	if !strings.HasPrefix(body, "字字") || strings.Contains(body, "字字字") {
		t.Fatalf("truncated body = %q", body)
	}
	if !strings.Contains(body, "[output truncated at 7 bytes]") {
		t.Fatalf("missing truncation note: %q", body)
	}
}

func TestBashScriptRunsInTheProjectDirAndReportsExitCode(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "my proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	m := "__AM_T__"
	run := func(cmd string, limit int) (string, int) {
		t.Helper()
		body, code, err := parseBashReply(runSh(t, bashScript(proj, cmd, m, limit)), m, limit)
		if err != nil {
			t.Fatal(err)
		}
		return body, code
	}
	out, code := run("pwd; echo err >&2; touch made", 4096)
	if code != 0 || !strings.Contains(out, "my proj") || !strings.Contains(out, "err") {
		t.Fatalf("pwd run: %q, %d", out, code)
	}
	if _, err := os.Stat(filepath.Join(proj, "made")); err != nil {
		t.Fatal("touch did not create the file in the project dir")
	}
	if body, code := run("echo before; exit 3", 4096); body != "before\n" || code != 3 {
		t.Fatalf("exit 3: %q, %d", body, code)
	}
	if body, code := run("cat; echo after", 4096); body != "after\n" || code != 0 {
		t.Fatalf("stdin must not swallow the script: %q, %d", body, code)
	}
	out, code = run("yes x | head -c 100000; exit 5", 50)
	if code != 5 || !strings.Contains(out, "[output truncated at 50 bytes]") {
		t.Fatalf("truncation: %q, %d", out, code)
	}
	body, code, err := parseBashReply(runSh(t, bashScript("/no/such/dir-am", "echo hi", m, 100)), m, 100)
	if err != nil {
		t.Fatal(err)
	}
	if code != 97 || strings.Contains(body, "hi") {
		t.Fatalf("missing dir must exit 97 without running: %q, %d", body, code)
	}
}

func TestReadAndWriteScriptsRoundTripThroughSh(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "p q")
	if err := os.MkdirAll(filepath.Join(proj, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(proj, "f.txt"), []byte("one\ntwo\n"), 0o644))
	must(os.WriteFile(filepath.Join(proj, "bin"), []byte("a\x00b"), 0o644))
	must(os.WriteFile(filepath.Join(proj, "sub", "x"), nil, 0o644))

	read := func(rel string) (readReply, error) {
		t.Helper()
		return parseReadReply(runSh(t, readScript(proj, rel)))
	}
	if r, err := read("f.txt"); err != nil || r.kind != readFile || r.text != "one\ntwo\n" {
		t.Fatalf("read f.txt: %+v, %v", r, err)
	}
	if r, err := read("nope"); err != nil || r.kind != readMissing {
		t.Fatalf("read missing: %+v, %v", r, err)
	}
	if _, err := read("bin"); err == nil {
		t.Fatal("binary file must be refused")
	}
	r, err := read("")
	if err != nil || r.kind != readDir {
		t.Fatalf("read dir: %+v, %v", r, err)
	}
	if got, err := renderDir(r.names); err != nil || got != "bin\nf.txt\nsub" {
		t.Fatalf("render dir: %q, %v", got, err)
	}

	write := func(script, data string) error {
		t.Helper()
		return parseWriteReply(runShWithStdin(t, script, data))
	}
	if err := write(createScript(proj, "sub/new.txt", len("hi\n")), "hi\n"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "sub", "new.txt")); string(got) != "hi\n" {
		t.Fatalf("created content = %q", got)
	}
	if err := write(createScript(proj, "f.txt", len("clobber")), "clobber"); err == nil {
		t.Fatal("create must not overwrite")
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "f.txt")); string(got) != "one\ntwo\n" {
		t.Fatalf("existing file changed: %q", got)
	}
	if err := write(createScript(proj, "no/dir/x", 1), "x"); err == nil {
		t.Fatal("create without parent must fail")
	}
	fpReply, err := read("f.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := write(replaceScript(proj, "f.txt", len("three\n"), fpReply.fp), "three\n"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "f.txt")); string(got) != "three\n" {
		t.Fatalf("replaced content = %q", got)
	}
	if err := write(replaceScript(proj, "ghost", 1, ""), "x"); err == nil {
		t.Fatal("replace of a missing file must fail")
	}
	if _, err := os.Stat(filepath.Join(proj, "ghost")); err == nil {
		t.Fatal("replace must not create the file")
	}
}

func TestReadReplyRejectsUnexpectedShapes(t *testing.T) {
	if r, err := parseReadReply("AM_MISSING\n"); err != nil || r.kind != readMissing {
		t.Fatalf("missing: %+v, %v", r, err)
	}
	for _, bad := range []string{"AM_BIG 99999999\n", "AM_FILE 3\nab", "AM_FILE 4\na\xf0\x90\x80", "garbage", ""} {
		if _, err := parseReadReply(bad); err == nil {
			t.Fatalf("parseReadReply(%q) must fail", bad)
		}
	}
}

func TestViewMatchesTheLocalEditorFormat(t *testing.T) {
	text := "a\nb\nc\n"
	if got, err := renderView(text, nil, false); err != nil || got != "1\ta\n2\tb\n3\tc\n" {
		t.Fatalf("full view: %q, %v", got, err)
	}
	cases := []struct {
		rng any
		ok  bool
		out string
	}{
		{[]any{json.Number("2"), json.Number("3")}, true, "2\tb\n3\tc\n"},
		{[]any{json.Number("2"), json.Number("-1")}, true, "2\tb\n3\tc\n"},
		{[]any{json.Number("0"), json.Number("1")}, false, ""},
		{[]any{json.Number("3"), json.Number("2")}, false, ""},
		{[]any{json.Number("1"), json.Number("9")}, false, ""},
		{[]any{json.Number("1.0"), json.Number("2")}, false, ""},
		{nil, false, ""},
		{"1-2", false, ""},
	}
	for _, c := range cases {
		got, err := renderView(text, c.rng, true)
		if c.ok != (err == nil) || got != c.out {
			t.Fatalf("view_range %v: %q, %v", c.rng, got, err)
		}
	}
	if _, err := renderView(strings.Repeat("x\n", 20000), nil, false); err == nil {
		t.Fatal("oversized view must be refused")
	}
}

func TestStrReplaceAndInsertFollowTheLocalRules(t *testing.T) {
	if got, err := applyStrReplace("a b c", "b", "X"); err != nil || got != "a X c" {
		t.Fatalf("replace: %q, %v", got, err)
	}
	for _, c := range [][2]string{{"a b b", "b"}, {"a", "z"}, {"a", ""}} {
		if _, err := applyStrReplace(c[0], c[1], "X"); err == nil {
			t.Fatalf("applyStrReplace(%q,%q) must fail", c[0], c[1])
		}
	}
	insert := map[uint64]string{0: "N\na\nb\n", 1: "a\nN\nb\n", 2: "a\nb\nN\n"}
	for line, want := range insert {
		base := "a\nb\n"
		if line == 2 {
			base = "a\nb"
		}
		if got, err := applyInsert(base, line, "N"); err != nil || got != want {
			t.Fatalf("insert %d: %q, %v", line, got, err)
		}
	}
	if _, err := applyInsert("a\n", 5, "N"); err == nil {
		t.Fatal("insert past the end must fail")
	}
}

func TestLossyUTF8MatchesRustReplacement(t *testing.T) {
	cases := map[string]string{
		"\xff\xfe":     "��",
		"a\xe4\xb8":    "a�",
		"\xed\xa0\x80": "���",
		"字ok":          "字ok",
	}
	for in, want := range cases {
		if got := lossyUTF8([]byte(in)); got != want {
			t.Fatalf("lossyUTF8(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestRustLinesSplitsLikeStrLines(t *testing.T) {
	cases := map[string][]string{
		"a\nb":       {"a", "b"},
		"a\r\nb\r\n": {"a", "b"},
		"a\r":        {"a\r"},
		"":           nil,
		"\n":         {""},
		"a\n\n":      {"a", ""},
	}
	for in, want := range cases {
		got := rustLines(in)
		if strings.Join(got, "|") != strings.Join(want, "|") || len(got) != len(want) {
			t.Fatalf("rustLines(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestBashCommandRunsThroughTheRemoteShell(t *testing.T) {
	port := &shellPort{}
	r := newTestRemote(t, t.TempDir(), port, true)
	out, err := r.Execute(context.Background(), Call{Name: "bash", Input: decodeInput(t, `{"command":"echo hi"}`)})
	if err != nil || out != "hi\n" {
		t.Fatalf("bash: %q, %v", out, err)
	}
	if port.callCount() != 1 {
		t.Fatalf("exec calls = %d", port.callCount())
	}
}

func TestBashExitStatusAndOutputCapReachTheCaller(t *testing.T) {
	r := newTestRemote(t, t.TempDir(), &shellPort{}, true)
	_, err := r.Execute(context.Background(), Call{Name: "bash", Input: decodeInput(t, `{"command":"echo nope; exit 3"}`)})
	if err == nil || err.Error() != "command failed (exit 3): nope\n" {
		t.Fatalf("exit 3 error: %v", err)
	}
	small, err := NewRemote(RemoteConfig{Host: "h1", Fence: ports.HostFence{HostID: "h1", Generation: 1}, Root: t.TempDir(), Limits: Limits{Timeout: 5 * time.Second, OutputBytes: 64}, Exec: &shellPort{}, Connected: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	out, err := small.Execute(context.Background(), Call{Name: "bash", Input: decodeInput(t, `{"command":"yes x | head -c 1000"}`)})
	if err != nil || !strings.HasSuffix(out, "\n[output truncated at 64 bytes]") {
		t.Fatalf("cap: %q, %v", out, err)
	}
}

func TestBashTimeoutKillsTheCommandAndReportsTimedOut(t *testing.T) {
	r, err := NewRemote(RemoteConfig{Host: "h1", Fence: ports.HostFence{HostID: "h1", Generation: 1}, Root: t.TempDir(), Limits: Limits{Timeout: 300 * time.Millisecond, OutputBytes: 1024}, Exec: &shellPort{}, Connected: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = r.Execute(context.Background(), Call{Name: "bash", Input: decodeInput(t, `{"command":"sleep 5"}`)})
	if err == nil || err.Error() != "command timed out" {
		t.Fatalf("timeout error: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timed-out command was not killed promptly")
	}
}

func TestBashCancellationIsReported(t *testing.T) {
	r := newTestRemote(t, t.TempDir(), &shellPort{}, true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := r.Execute(ctx, Call{Name: "bash", Input: decodeInput(t, `{"command":"sleep 5"}`)})
	if err == nil || err.Error() != "cancelled" {
		t.Fatalf("cancel error: %v", err)
	}
}

func TestRefusedBeforeAnySSHCall(t *testing.T) {
	port := &shellPort{}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name string
		conn bool
		ctx  context.Context
		call Call
		want string
	}{
		{"kill guard", true, context.Background(), Call{Name: "bash", Input: map[string]any{"command": "pkill -f node"}}, killguard.PKILLDeny},
		{"too large", true, context.Background(), Call{Name: "bash", Input: map[string]any{"command": strings.Repeat("x", maxCommand+1)}}, "command is too large"},
		{"not connected", false, context.Background(), Call{Name: "bash", Input: map[string]any{"command": "true"}}, "host `h1` is not connected"},
		{"restart", true, context.Background(), Call{Name: "bash", Input: map[string]any{"command": "true", "restart": true}}, "persistent shell restart is unsupported"},
		{"missing command", true, context.Background(), Call{Name: "bash", Input: map[string]any{}}, "missing command"},
		{"unsupported tool", true, context.Background(), Call{Name: "nope"}, "unsupported tool"},
		{"cancelled", true, cancelled, Call{Name: "bash", Input: map[string]any{"command": "true"}}, "cancelled"},
		{"missing editor command", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"path": "f.txt"}}, "missing editor command"},
		{"missing path", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "view"}}, "missing path"},
		{"unsupported editor command", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "delete", "path": "f.txt"}}, "unsupported editor command"},
		{"traversal", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "view", "path": "../x"}}, "invalid path traversal"},
		{"absolute outside", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "view", "path": "/etc/passwd"}}, "path outside project"},
		{"nul path", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "view", "path": "a\x00b"}}, "invalid path"},
		{"create missing text", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "create", "path": "x.txt"}}, "missing file_text"},
		{"create root", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "create", "path": ".", "file_text": "x"}}, "file path required"},
		{"create oversized", true, context.Background(), Call{Name: editorTool, Input: map[string]any{"command": "create", "path": "x.txt", "file_text": strings.Repeat("x", maxFile+1)}}, "file size limit exceeded"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			before := port.callCount()
			r := newTestRemote(t, t.TempDir(), port, c.conn)
			ctx := c.ctx
			_, err := r.Execute(ctx, c.call)
			if err == nil || err.Error() != c.want {
				t.Fatalf("error = %v; want %q", err, c.want)
			}
			if port.callCount() != before {
				t.Fatalf("refused call reached the host (%d exec calls)", port.callCount()-before)
			}
		})
	}
}

func TestEditorOperationsRunOverTheRemoteShell(t *testing.T) {
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "f.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(proj, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, &shellPort{}, true)
	ctx := context.Background()
	run := func(in string) (string, error) {
		t.Helper()
		return r.Execute(ctx, Call{Name: editorTool, Input: decodeInput(t, in)})
	}
	if out, err := run(`{"command":"view","path":"f.txt"}`); err != nil || out != "1\tone\n2\ttwo\n" {
		t.Fatalf("view: %q, %v", out, err)
	}
	if out, err := run(`{"command":"view","path":"f.txt","view_range":[2,-1]}`); err != nil || out != "2\ttwo\n" {
		t.Fatalf("view range: %q, %v", out, err)
	}
	if out, err := run(`{"command":"view","path":"."}`); err != nil || out != "f.txt\nsub" {
		t.Fatalf("view dir: %q, %v", out, err)
	}
	if out, err := run(`{"command":"view","path":"/workspace/f.txt"}`); err != nil || !strings.HasPrefix(out, "1\tone") {
		t.Fatalf("workspace alias: %q, %v", out, err)
	}
	if out, err := run(`{"command":"str_replace","path":"f.txt","old_str":"two","new_str":"TWO"}`); err != nil || out != "updated" {
		t.Fatalf("str_replace: %q, %v", out, err)
	}
	if out, err := run(`{"command":"insert","path":"f.txt","insert_line":1,"new_str":"N"}`); err != nil || out != "updated" {
		t.Fatalf("insert: %q, %v", out, err)
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "f.txt")); string(got) != "one\nN\nTWO\n" {
		t.Fatalf("edited content = %q", got)
	}
	if out, err := run(`{"command":"create","path":"sub/new.txt","file_text":""}`); err != nil || out != "created" {
		t.Fatalf("create empty: %q, %v", out, err)
	}
	if _, err := run(`{"command":"create","path":"sub/new.txt","file_text":"again"}`); err == nil || err.Error() != "path open refused" {
		t.Fatalf("create over existing: %v", err)
	}
	if _, err := run(`{"command":"view","path":"ghost"}`); err == nil || err.Error() != "path cannot be resolved" {
		t.Fatalf("view missing: %v", err)
	}
	if _, err := run(`{"command":"str_replace","path":"f.txt","old_str":"zzz","new_str":"x"}`); err == nil || err.Error() != "old_str must match exactly once" {
		t.Fatalf("no match: %v", err)
	}
	names := []string{}
	entries, _ := os.ReadDir(proj)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "f.txt,sub" {
		t.Fatalf("project entries changed: %v", names)
	}
}

func TestRemotePathPrefixIsPrependedToBashOnly(t *testing.T) {
	port := &shellPort{}
	r, err := NewRemote(RemoteConfig{Host: "h1", Fence: ports.HostFence{HostID: "h1", Generation: 1}, Root: t.TempDir(), RemotePath: "/opt/x/bin", Limits: Limits{Timeout: 5 * time.Second, OutputBytes: 4096}, Exec: port, Connected: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Execute(context.Background(), Call{Name: "bash", Input: map[string]any{"command": "true"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(port.calls[0], "export PATH='/opt/x/bin':\"$PATH\"\n") {
		t.Fatalf("bash script lacks PATH prefix: %q", port.calls[0][:40])
	}
}

func TestTransportFailuresAreReportedPerTool(t *testing.T) {
	port := &refusingPort{}
	r := newTestRemote(t, t.TempDir(), port, true)
	ctx := context.Background()
	if _, err := r.Execute(ctx, Call{Name: "bash", Input: map[string]any{"command": "true"}}); err == nil || err.Error() != "remote command could not run: ssh refused" {
		t.Fatalf("bash transport: %v", err)
	}
	if _, err := r.Execute(ctx, Call{Name: editorTool, Input: map[string]any{"command": "view", "path": "f.txt"}}); err == nil || err.Error() != "remote read failed: ssh refused" {
		t.Fatalf("read transport: %v", err)
	}
	if _, err := r.Execute(ctx, Call{Name: editorTool, Input: map[string]any{"command": "create", "path": "f.txt", "file_text": "x"}}); err == nil || err.Error() != "remote write failed: ssh refused" {
		t.Fatalf("write transport: %v", err)
	}
}

func TestNewRemoteRejectsBadLimitsAndWiring(t *testing.T) {
	base := RemoteConfig{Host: "h1", Fence: ports.HostFence{HostID: "h1", Generation: 1}, Root: "/srv/p", Limits: Limits{Timeout: time.Second, OutputBytes: 1024}, Exec: &shellPort{}, Connected: func() bool { return true }}
	bad := map[string]func(c *RemoteConfig){
		"zero timeout":   func(c *RemoteConfig) { c.Limits.Timeout = 0 },
		"long timeout":   func(c *RemoteConfig) { c.Limits.Timeout = 301 * time.Second },
		"zero output":    func(c *RemoteConfig) { c.Limits.OutputBytes = 0 },
		"huge output":    func(c *RemoteConfig) { c.Limits.OutputBytes = 1024*1024 + 1 },
		"relative root":  func(c *RemoteConfig) { c.Root = "proj" },
		"nil exec":       func(c *RemoteConfig) { c.Exec = nil },
		"nil connection": func(c *RemoteConfig) { c.Connected = nil },
	}
	for name, mutate := range bad {
		c := base
		mutate(&c)
		if _, err := NewRemote(c); err == nil {
			t.Fatalf("%s must be rejected", name)
		}
	}
	if _, err := NewRemote(base); err != nil {
		t.Fatal(err)
	}
}

func TestEditorRefusalsAfterReadingTheTarget(t *testing.T) {
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"insert line float", `{"command":"insert","path":"f.txt","insert_line":1.5,"new_str":"x"}`, "invalid insert_line"},
		{"insert line negative", `{"command":"insert","path":"f.txt","insert_line":-1,"new_str":"x"}`, "invalid insert_line"},
		{"insert line missing", `{"command":"insert","path":"f.txt","new_str":"x"}`, "invalid insert_line"},
		{"insert past end", `{"command":"insert","path":"f.txt","insert_line":9,"new_str":"x"}`, "invalid insert_line"},
		{"view_range null", `{"command":"view","path":".","view_range":null}`, "view_range requires a file"},
		{"str_replace on dir", `{"command":"str_replace","path":".","old_str":"a","new_str":"b"}`, "only single-link regular files are editable"},
		{"str_replace missing old_str", `{"command":"str_replace","path":"f.txt","new_str":"b"}`, "missing old_str"},
		{"oversized result", `{"command":"insert","path":"f.txt","insert_line":0,"new_str":"` + strings.Repeat("x", maxFile) + `"}`, "file size limit exceeded"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			port := &shellPort{}
			r := newTestRemote(t, proj, port, true)
			_, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, c.in)})
			if err == nil || err.Error() != c.want {
				t.Fatalf("error = %v; want %q", err, c.want)
			}
			if port.callCount() != 1 || port.writeCount() != 0 {
				t.Fatalf("want exactly one read and no write before refusal, got %d calls, %d writes", port.callCount(), port.writeCount())
			}
		})
	}
}

func TestInsertLineAcceptsPlainFloatInput(t *testing.T) {
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "f.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, &shellPort{}, true)
	var in map[string]any
	if err := json.Unmarshal([]byte(`{"command":"insert","path":"f.txt","insert_line":1,"new_str":"N"}`), &in); err != nil {
		t.Fatal(err)
	}
	if _, ok := in["insert_line"].(float64); !ok {
		t.Fatalf("insert_line decoded as %T; want float64", in["insert_line"])
	}
	if out, err := r.Execute(context.Background(), Call{Name: editorTool, Input: in}); err != nil || out != "updated" {
		t.Fatalf("insert with float64 line: %q, %v", out, err)
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "f.txt")); string(got) != "one\nN\ntwo\n" {
		t.Fatalf("edited content = %q", got)
	}
}

type truncatingPort struct{ *shellPort }

func (p truncatingPort) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if len(stdin) > 1 {
		stdin = stdin[:len(stdin)/2]
	}
	return p.shellPort.Exec(ctx, fence, cmd, stdin)
}

type changingPort struct {
	*shellPort
	path string
	data string
	done bool
}

func (p *changingPort) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if stdin != nil && !p.done {
		p.done = true
		if err := os.WriteFile(p.path, []byte(p.data), 0o644); err != nil {
			return ports.ExecResult{}, err
		}
	}
	return p.shellPort.Exec(ctx, fence, cmd, stdin)
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func TestRemoteEditCutTransferLeavesOriginalIntact(t *testing.T) {
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "f.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, truncatingPort{&shellPort{}}, true)
	ctx := context.Background()
	if _, err := r.Execute(ctx, Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"f.txt","old_str":"two","new_str":"TWO"}`)}); err == nil {
		t.Fatal("a cut transfer must fail")
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "f.txt")); string(got) != "one\ntwo\n" {
		t.Fatalf("cut transfer changed the original: %q", got)
	}
	if got := dirNames(t, proj); got != "f.txt" {
		t.Fatalf("cut transfer left entries behind: %v", got)
	}
	if _, err := r.Execute(ctx, Call{Name: editorTool, Input: decodeInput(t, `{"command":"create","path":"new.txt","file_text":"created-content\n"}`)}); err == nil {
		t.Fatal("a cut create must fail")
	}
	if _, err := os.Lstat(filepath.Join(proj, "new.txt")); err == nil {
		t.Fatal("cut create left a partial file")
	}
	if got := dirNames(t, proj); got != "f.txt" {
		t.Fatalf("cut create left entries behind: %v", got)
	}
}

func TestRemoteEditRejectsTargetChangedAfterRead(t *testing.T) {
	proj := t.TempDir()
	target := filepath.Join(proj, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	port := &changingPort{shellPort: &shellPort{}, path: target, data: "changed externally\n"}
	r := newTestRemote(t, proj, port, true)
	_, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"f.txt","old_str":"two","new_str":"TWO"}`)})
	if err == nil || err.Error() != "file changed during edit" {
		t.Fatalf("error = %v; want file changed during edit", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "changed externally\n" {
		t.Fatalf("external change overwritten: %q", got)
	}
	if got := dirNames(t, proj); got != "f.txt" {
		t.Fatalf("rejected edit left entries behind: %v", got)
	}
}

func TestRemoteEditThroughSymlinkKeepsLinkAndUpdatesTarget(t *testing.T) {
	proj := t.TempDir()
	sub := filepath.Join(proj, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sub, "real.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(proj, "link.txt")
	if err := os.Symlink("sub/real.txt", link); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, &shellPort{}, true)
	if out, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"link.txt","old_str":"two","new_str":"TWO"}`)}); err != nil || out != "updated" {
		t.Fatalf("str_replace through symlink: %q, %v", out, err)
	}
	st, err := os.Lstat(link)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link.txt is no longer a symlink: %v %v", st, err)
	}
	if dest, _ := os.Readlink(link); dest != "sub/real.txt" {
		t.Fatalf("link target = %q; want sub/real.txt", dest)
	}
	if got, _ := os.ReadFile(target); string(got) != "one\nTWO\n" {
		t.Fatalf("target content = %q", got)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("target mode = %v, %v; want 640", info.Mode(), err)
	}
	if got := dirNames(t, proj); got != "link.txt,sub" {
		t.Fatalf("project entries changed: %v", got)
	}
	if got := dirNames(t, sub); got != "real.txt" {
		t.Fatalf("target dir entries changed: %v", got)
	}
}

func TestEditorScriptsRunUnderDashAndBash(t *testing.T) {
	for _, shell := range []string{"dash", "bash"} {
		shell := shell
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s not available", shell)
			}
			proj := t.TempDir()
			sub := filepath.Join(proj, "sub")
			if err := os.Mkdir(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(sub, "real.txt")
			if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("sub/real.txt", filepath.Join(proj, "link.txt")); err != nil {
				t.Fatal(err)
			}
			script := func(s string) string {
				t.Helper()
				cmd := exec.Command(shell, "-s")
				cmd.Stdin = strings.NewReader(s)
				var out bytes.Buffer
				cmd.Stdout = &out
				if err := cmd.Run(); err != nil {
					t.Fatalf("%s script must exit 0: %v", shell, err)
				}
				return out.String()
			}
			withStdin := func(s, data string) string {
				t.Helper()
				cmd := exec.Command(shell, "-c", s)
				cmd.Stdin = strings.NewReader(data)
				var out bytes.Buffer
				cmd.Stdout = &out
				if err := cmd.Run(); err != nil {
					t.Fatal(err)
				}
				return out.String()
			}
			reply, err := parseReadReply(script(readScript(proj, "link.txt")))
			if err != nil || reply.kind != readFile {
				t.Fatalf("read through symlink: %+v, %v", reply, err)
			}
			if err := parseWriteReply(withStdin(replaceScript(proj, "link.txt", len("one\nTWO\n"), reply.fp), "one\nTWO\n")); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(target); string(got) != "one\nTWO\n" {
				t.Fatalf("target content = %q", got)
			}
			if st, err := os.Lstat(filepath.Join(proj, "link.txt")); err != nil || st.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("link.txt is no longer a symlink: %v, %v", st, err)
			}
			if err := parseWriteReply(withStdin(createScript(proj, "sub/new.txt", len("hi\n")), "hi\n")); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(filepath.Join(proj, "sub", "new.txt")); string(got) != "hi\n" {
				t.Fatalf("created content = %q", got)
			}
			if got := dirNames(t, sub); got != "new.txt,real.txt" {
				t.Fatalf("target dir entries changed: %v", got)
			}
		})
	}
}

func TestRemoteEditReadOnlyTargetFailsAndStaysIntact(t *testing.T) {
	proj := t.TempDir()
	target := filepath.Join(proj, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, &shellPort{}, true)
	_, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"f.txt","old_str":"two","new_str":"TWO"}`)})
	if err == nil || err.Error() != "file write failed" {
		t.Fatalf("error = %v; want file write failed", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "one\ntwo\n" {
		t.Fatalf("read-only target changed: %q", got)
	}
	if st, _ := os.Stat(target); st.Mode().Perm() != 0o444 {
		t.Fatalf("mode = %o; want 444", st.Mode().Perm())
	}
	if got := dirNames(t, proj); got != "f.txt" {
		t.Fatalf("failed edit left entries behind: %v", got)
	}
}

func TestRemoteEditWritableFileInReadOnlyDirUsesInPlaceCopy(t *testing.T) {
	proj := t.TempDir()
	sub := filepath.Join(proj, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sub, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })
	r := newTestRemote(t, proj, &shellPort{}, true)
	if out, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"sub/f.txt","old_str":"two","new_str":"TWO"}`)}); err != nil || out != "updated" {
		t.Fatalf("str_replace in read-only dir: %q, %v", out, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "one\nTWO\n" {
		t.Fatalf("content = %q", got)
	}
	if got := dirNames(t, sub); got != "f.txt" {
		t.Fatalf("edit left entries behind: %v", got)
	}
}

func TestRemoteEditHardLinkedFileUsesInPlaceCopy(t *testing.T) {
	proj := t.TempDir()
	target := filepath.Join(proj, "f.txt")
	other := filepath.Join(proj, "other.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, other); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, &shellPort{}, true)
	if out, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"f.txt","old_str":"two","new_str":"TWO"}`)}); err != nil || out != "updated" {
		t.Fatalf("str_replace hard-linked file: %q, %v", out, err)
	}
	for _, p := range []string{target, other} {
		if got, _ := os.ReadFile(p); string(got) != "one\nTWO\n" {
			t.Fatalf("%s content = %q", p, got)
		}
	}
	if got := dirNames(t, proj); got != "f.txt,other.txt" {
		t.Fatalf("edit left entries behind: %v", got)
	}
}

func TestEditorCreateFallsBackWhenLinkFailsAndTrapCleansTemp(t *testing.T) {
	for _, shell := range []string{"dash", "bash"} {
		shell := shell
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s not available", shell)
			}
			proj := t.TempDir()
			stub := filepath.Join(proj, "stub")
			if err := os.Mkdir(stub, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stub, "ln"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			runWith := func(script, data string) string {
				t.Helper()
				cmd := exec.Command(shell, "-c", script)
				cmd.Stdin = strings.NewReader(data)
				cmd.Env = append(os.Environ(), "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"))
				var out bytes.Buffer
				cmd.Stdout = &out
				if err := cmd.Run(); err != nil {
					t.Fatal(err)
				}
				return out.String()
			}
			if err := parseWriteReply(runWith(createScript(proj, "new.txt", len("hi\n")), "hi\n")); err != nil {
				t.Fatalf("create without hard links: %v", err)
			}
			if got, _ := os.ReadFile(filepath.Join(proj, "new.txt")); string(got) != "hi\n" {
				t.Fatalf("created content = %q", got)
			}
			if err := parseWriteReply(runWith(createScript(proj, "new.txt", len("again\n")), "again\n")); err == nil {
				t.Fatal("second create must not overwrite")
			}
			if got, _ := os.ReadFile(filepath.Join(proj, "new.txt")); string(got) != "hi\n" {
				t.Fatalf("existing file overwritten: %q", got)
			}
			if got := dirNames(t, proj); got != "new.txt,stub" {
				t.Fatalf("create left entries behind: %v", got)
			}
		})
	}
}

func TestReplaceScriptTrapRemovesTempWhenShellIsKilled(t *testing.T) {
	for _, shell := range []string{"dash", "bash"} {
		shell := shell
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s not available", shell)
			}
			proj := t.TempDir()
			target := filepath.Join(proj, "f.txt")
			if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			readCmd := exec.Command(shell, "-s")
			readCmd.Stdin = strings.NewReader(readScript(proj, "f.txt"))
			var readOut bytes.Buffer
			readCmd.Stdout = &readOut
			if err := readCmd.Run(); err != nil {
				t.Fatal(err)
			}
			reply, err := parseReadReply(readOut.String())
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shell, "-c", replaceScript(proj, "f.txt", len("one\nTWO\n"), reply.fp))
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			go func() {
				_, _ = stdin.Write([]byte("one\n"))
				time.Sleep(300 * time.Millisecond)
			}()
			time.Sleep(500 * time.Millisecond)
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = stdin.Close()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s shell did not exit after TERM", shell)
			}
			time.Sleep(300 * time.Millisecond)
			if got, _ := os.ReadFile(target); string(got) != "one\ntwo\n" {
				t.Fatalf("killed transfer changed the original: %q", got)
			}
			if got := dirNames(t, proj); got != "f.txt" {
				t.Fatalf("killed shell left entries behind: %v", got)
			}
		})
	}
}

func TestReplaceScriptKilledBeforeTheInPlaceCopyKeepsTheOriginal(t *testing.T) {
	for _, shell := range []string{"dash", "bash"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s not available", shell)
			}
			proj := t.TempDir()
			target := filepath.Join(proj, "f.txt")
			if err := os.WriteFile(target, []byte("one\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(target, filepath.Join(proj, "g.txt")); err != nil {
				t.Fatal(err)
			}
			copyLine := "cat -- \"$t\" > \"$p\" ||"
			script := replaceScript(proj, "f.txt", len("TWO\n"), "")
			if strings.Count(script, copyLine) != 1 {
				t.Fatalf("in-place copy line not found once:\n%s", script)
			}
			cmd := exec.Command(shell, "-c", strings.Replace(script, copyLine, "kill -TERM $$\n"+copyLine, 1))
			cmd.Stdin = strings.NewReader("TWO\n")
			out, _ := cmd.CombinedOutput()
			if strings.Contains(string(out), "AM_OK") {
				t.Fatalf("a killed write reported success: %s", out)
			}
			if got, _ := os.ReadFile(target); string(got) != "one\n" {
				t.Fatalf("a killed write changed the original: %q", got)
			}
			if got := dirNames(t, proj); got != "f.txt,g.txt" && got != "f.txt g.txt" {
				t.Fatalf("a killed write left entries behind: %v", got)
			}
		})
	}
}

func TestReplaceScriptKeepsTheContentWhenTheModeHidesTheTempFromItsOwner(t *testing.T) {
	for _, shell := range []string{"dash", "bash"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s not available", shell)
			}
			proj := t.TempDir()
			target := filepath.Join(proj, "f.txt")
			if err := os.WriteFile(target, []byte("one\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(target, 0o200); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shell, "-c", "mv() { return 1; }\n"+replaceScript(proj, "f.txt", len("TWO\n"), ""))
			cmd.Stdin = strings.NewReader("TWO\n")
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "AM_OK") {
				t.Fatalf("in-place copy failed: %v %s", err, out)
			}
			if err := os.Chmod(target, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(target); string(got) != "TWO\n" {
				t.Fatalf("content = %q", got)
			}
		})
	}
}

func TestRemoteEditKeepsPermissionsAndLeavesNoTemp(t *testing.T) {
	proj := t.TempDir()
	target := filepath.Join(proj, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	r := newTestRemote(t, proj, &shellPort{}, true)
	if out, err := r.Execute(context.Background(), Call{Name: editorTool, Input: decodeInput(t, `{"command":"str_replace","path":"f.txt","old_str":"two","new_str":"TWO"}`)}); err != nil || out != "updated" {
		t.Fatalf("str_replace: %q, %v", out, err)
	}
	st, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o; want 640", st.Mode().Perm())
	}
	if got := dirNames(t, proj); got != "f.txt" {
		t.Fatalf("edit left entries behind: %v", got)
	}
}

func TestRemoteBashNeedsNoTempFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	out := runSh(t, bashScript(dir, "printf abcdef; exit 42", "marker", 3))
	body, code, err := parseBashReply(out, "marker", 3)
	if err != nil || code != 42 || !strings.HasPrefix(body, "abc") {
		t.Fatal(out, err)
	}
}
