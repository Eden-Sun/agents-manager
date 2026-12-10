package transcript

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type scriptExec struct {
	mu   sync.Mutex
	seen []string
	out  func(script string) string
}

func (*scriptExec) PortMode() ports.Mode { return ports.ModeLive }

func (s *scriptExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	s.mu.Lock()
	s.seen = append(s.seen, cmd)
	s.mu.Unlock()
	return ports.ExecResult{Stdout: s.out(cmd)}, nil
}

func (*scriptExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return nil
}

func (*scriptExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, nil
}

type liveSessionHost struct {
	*fakeHost
	mu    sync.Mutex
	sid   string
	roots []string
}

func (h *liveSessionHost) HerdrSession(context.Context, RunRow) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sid, h.sid != ""
}

func (h *liveSessionHost) ClaudeRoots(context.Context, BotRow, RunRow) ([]string, error) {
	return h.roots, nil
}

func TestPendingTailUsesLiveHerdrSession(t *testing.T) {
	ex := &scriptExec{out: func(script string) string {
		sid, question := "sess-old", "Q-old"
		if strings.Contains(script, "sess-new") {
			sid, question = "sess-new", "Q-new"
		}
		return claudeLogMark + "\n/Users/me/.claude/projects/-Users-me-project-wt/" + sid + ".jsonl\n" + question
	}}
	site := Site{Host: "mac_builder", Exec: ex}
	h := &liveSessionHost{fakeHost: &fakeHost{}, sid: "sess-old", roots: []string{"/Users/me/.claude"}}
	recorded := "/Users/me/.claude/projects/-Users-me-project-wt/sess-old.jsonl"
	run := RunRow{ID: "run-1", NativeSessionID: &[]string{"sess-old"}[0], TranscriptPath: &recorded}
	old, ok, err := ClaudePendingTail(context.Background(), h, site, BotRow{ID: "b"}, run, 512*1024)
	if err != nil || !ok || old != "Q-old" {
		t.Fatalf("%q %v %v", old, ok, err)
	}
	h.mu.Lock()
	h.sid = "sess-new"
	h.mu.Unlock()
	fresh, ok, err := ClaudePendingTail(context.Background(), h, site, BotRow{ID: "b"}, run, 512*1024)
	if err != nil || !ok || fresh != "Q-new" {
		t.Fatalf("DB 還記舊 session 時也不能回傳舊題: %q %v %v", fresh, ok, err)
	}
	var sawOld, sawNew bool
	for _, s := range ex.seen {
		sawOld = sawOld || strings.Contains(s, "sess-old")
		sawNew = sawNew || strings.Contains(s, "sess-new")
	}
	if !sawOld || !sawNew {
		t.Fatalf("%q", ex.seen)
	}
	if !strings.Contains(ex.seen[0], "524288") || !strings.Contains(ex.seen[0], "'"+recorded+"'") || strings.Contains(ex.seen[1], recorded) {
		t.Fatalf("the tail size is the caller's and only a recorded path of the live session is passed: %q", ex.seen)
	}
}

func TestPendingTailWithoutALiveSessionOrRootsReadsNothing(t *testing.T) {
	ex := &scriptExec{out: func(string) string { return claudeLogMark + "\n/p\nbody" }}
	site := Site{Host: "mac_builder", Exec: ex}
	run := RunRow{ID: "run-1", NativeSessionID: &[]string{"sess-1"}[0]}
	for _, h := range []*liveSessionHost{
		{fakeHost: &fakeHost{}, sid: "", roots: []string{"/r"}},
		{fakeHost: &fakeHost{}, sid: "bad/sid", roots: []string{"/r"}},
		{fakeHost: &fakeHost{}, sid: "sess-1"},
	} {
		if body, ok, err := ClaudePendingTail(context.Background(), h, site, BotRow{}, run, 10); ok || body != "" || err != nil {
			t.Fatalf("%+v: %q %v %v", h, body, ok, err)
		}
	}
	if len(ex.seen) != 0 {
		t.Fatalf("no read at all: %q", ex.seen)
	}
}

func TestAForgedRecordedPathOfTheLiveSessionIsNotRead(t *testing.T) {
	ex := &scriptExec{out: func(string) string { return claudeLogMark + "\n/p\nbody" }}
	site := Site{Host: "mac_builder", Exec: ex}
	roots := []string{"/Users/me/.claude"}
	if _, ok, _ := ClaudePendingTailForSession(context.Background(), site, roots, "sess-1", "/Users/other/.claude/projects/-w/sess-1.jsonl", 10); ok || len(ex.seen) != 0 {
		t.Fatal("a recorded path naming this session outside the roots refuses the read")
	}
	if body, ok, _ := ClaudePendingTailForSession(context.Background(), site, roots, "sess-1", "/elsewhere/other.jsonl", 10); !ok || body != "body" || strings.Contains(ex.seen[0], "/elsewhere") {
		t.Fatalf("a recorded path of another session is ignored, not passed: %q", ex.seen)
	}
	if _, ok, _ := ClaudePendingTailForSession(context.Background(), site, nil, "sess-1", "", 10); ok {
		t.Fatal("no roots, no read")
	}
}

func TestAnInvalidSessionIDNeverReachesTheTranscriptRead(t *testing.T) {
	ex := &scriptExec{out: func(string) string { return claudeLogMark + "\n/p\nbody" }}
	site := Site{Host: "mac_builder", Exec: ex}
	roots := []string{"/Users/me/.claude"}
	for _, sid := range []string{"", "..", "../../etc/passwd", "sess-1/../../x", "a/b", "sess 1", "sess-1;rm", strings.Repeat("a", 65)} {
		for _, rec := range []string{"", "/Users/me/.claude/projects/-w/" + sid + ".jsonl"} {
			body, ok, err := ClaudePendingTailForSession(context.Background(), site, roots, sid, rec, 10)
			if ok || body != "" || err != nil {
				t.Fatalf("%q %q: %q %v %v", sid, rec, body, ok, err)
			}
		}
	}
	if len(ex.seen) != 0 {
		t.Fatalf("an unsafe session id must not reach the host: %q", ex.seen)
	}
	if _, ok, _ := ClaudePendingTailForSession(context.Background(), site, roots, "sess-1", "", 10); !ok || len(ex.seen) != 1 {
		t.Fatal("a valid id still reads", ex.seen)
	}
}

func TestARecordedPathMustSitUnderARootsProjectsDir(t *testing.T) {
	roots := []string{"/Users/me/.claude-x", "/Users/me/.claude"}
	ok := func(p string) bool { return WithinProjects(p, roots) }
	if !ok("/Users/me/.claude-x/projects/-work/s.jsonl") {
		t.Fatal("root x")
	}
	if !ok("/Users/me/.claude/projects/-work/s.jsonl") {
		t.Fatal("~/.claude 也是這顆 bot 的 root")
	}
	for _, bad := range []string{
		"/Users/me/.claude-y/projects/-work/s.jsonl",
		"/Users/me/.claude-xx/projects/-work/s.jsonl",
		"/Users/me/.claude-x/projects/../../.claude-y/projects/-w/s.jsonl",
		"/Users/me/.claude-x/other/s.jsonl",
		"/Users/me/.claude-x/projects/-work/s.txt",
		"relative/projects/-work/s.jsonl",
		"/Users/me/.claude-x/projects/-work/s\n.jsonl",
		"/etc/passwd",
	} {
		if ok(bad) {
			t.Fatalf("%q", bad)
		}
	}
}

func TestFileStemMatchesRustPath(t *testing.T) {
	for in, want := range map[string]string{"/a/b/s.jsonl": "s", "s": "s", "/a/.x": ".x", "/a/b.c.d": "b.c", "/a/b/": "b", "": "", "/": ""} {
		if got := fileStem(in); got != want {
			t.Fatalf("%q: %q want %q", in, got, want)
		}
	}
}
