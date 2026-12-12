package transcriptread

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

var (
	ctx   = context.Background()
	files = localfs.New()
)

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, p, body string) {
	t.Helper()
	mkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func openable(p string) bool {
	h, err := files.OpenRegular(ctx, p)
	if err == nil {
		_ = h.Close()
	}
	return err == nil
}

func TestASymlinkOutOfTheRootIsNotInsideIt(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, outside+"/s.jsonl", "{}\n")
	mkdir(t, root+"/projects")
	symlink(t, outside, root+"/projects/-work")
	symlink(t, outside+"/s.jsonl", root+"/projects/link.jsonl")
	roots := []string{root + "/projects"}
	for _, p := range []string{"projects/-work/s.jsonl", "projects/link.jsonl", "projects/-work/new.jsonl"} {
		if PathWithinRoots(ctx, files, root+"/"+p, roots) {
			t.Error(p)
		}
	}
	mkdir(t, root+"/projects/-real")
	if !PathWithinRoots(ctx, files, root+"/projects/-real/not-yet-written.jsonl", roots) {
		t.Error("unwritten file inside root")
	}
}

func TestASymlinkedProjectsRootCannotExpandTheTrustedBoundary(t *testing.T) {
	base := t.TempDir()
	write(t, base+"/other/projects/-work/foreign.jsonl", "secret\n")
	mkdir(t, base+"/own")
	symlink(t, base+"/other/projects", base+"/own/projects")
	if PathWithinRoots(ctx, files, base+"/own/projects/-work/foreign.jsonl", []string{base + "/own/projects"}) {
		t.Fatal("symlinked root")
	}
}

func TestASymlinkedSessionsRootCannotExpandIdentityLookup(t *testing.T) {
	base := t.TempDir()
	write(t, base+"/other/sessions/123.json", `{"pid":123}`)
	mkdir(t, base+"/own")
	symlink(t, base+"/other/sessions", base+"/own/sessions")
	if openable(base + "/own/sessions/123.json") {
		t.Fatal("read through another identity's root")
	}
}

func TestTranscriptReaderRefusesFinalSymlinksAndHardLinks(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/source.jsonl", "private transcript\n")
	symlink(t, dir+"/source.jsonl", dir+"/symlink.jsonl")
	if openable(dir + "/symlink.jsonl") {
		t.Fatal("symlink")
	}
	if err := os.Link(dir+"/source.jsonl", dir+"/hardlink.jsonl"); err != nil {
		t.Fatal(err)
	}
	if openable(dir + "/hardlink.jsonl") {
		t.Fatal("hardlink")
	}
}

func TestADeviceIsNotReadAndACutFirstLineIsTolerated(t *testing.T) {
	if _, ok := ReadTail(ctx, files, "/dev/zero", 4096); ok {
		t.Fatal("device")
	}
	p := t.TempDir() + "/t.jsonl"
	write(t, p, strings.Repeat("x", 10_000)+"\n{\"a\":1}\n{\"b\":")
	got, ok := ReadTail(ctx, files, p, 64)
	if !ok || len(got) > 64 || !strings.HasSuffix(got, `{"b":`) {
		t.Fatal(got, ok)
	}
}

func TestReadSinceReturnsTheGrowthAndRefusesAShrunkOrOversizedFile(t *testing.T) {
	p := t.TempDir() + "/t.jsonl"
	write(t, p, "abcdef")
	if got, err := ReadSince(ctx, files, p, 4, "transcript"); err != nil || string(got) != "ef" {
		t.Fatal(string(got), err)
	}
	if _, err := ReadSince(ctx, files, p, 7, "transcript"); err == nil || err.Error() != "transcript shrank below the baseline" {
		t.Fatal(err)
	}
	if err := os.Truncate(p, MaxSinceBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSince(ctx, files, p, 0, "rollout"); err == nil || err.Error() != "rollout grew by more than 33554432 bytes since the baseline" {
		t.Fatal(err)
	}
}

type fake struct {
	kind                string
	local, known        bool
	claude, codex, agyH string
}

func (f fake) Kind() string                                   { return f.kind }
func (f fake) IsLocal(context.Context) (bool, bool)           { return f.local, f.known }
func (f fake) ClaudeConfigDir(context.Context) (string, bool) { return f.claude, f.claude != "" }
func (f fake) CodexHome(context.Context) (string, bool)       { return f.codex, f.codex != "" }
func (f fake) AgyHome(context.Context) (string, bool)         { return f.agyH, f.agyH != "" }

func localBot(kind string) fake { return fake{kind: kind, local: true, known: true} }

func TestRootsFollowTheKindAndAMissingFactMeansNoRoot(t *testing.T) {
	f := localBot("claude")
	if len(TrustedRootsFor(ctx, f)) != 0 {
		t.Fatal("no config dir")
	}
	f.claude = "/b/.claude-own"
	codex := localBot("codex")
	codex.codex = "/b/.codex"
	agy := localBot("agy")
	if len(TrustedRootsFor(ctx, agy)) != 0 {
		t.Fatal("no agy home")
	}
	agy.agyH = "/b"
	for want, f := range map[string]fake{"/b/.claude-own/projects": f, "/b/.codex/sessions": codex, "/b/.gemini/antigravity-cli/brain": agy} {
		if got := TrustedRootsFor(ctx, f); !slices.Equal(got, []string{want}) {
			t.Error(got, want)
		}
	}
	if len(TrustedRootsFor(ctx, localBot("grok"))) != 0 {
		t.Fatal("grok")
	}
}

func allowed(t *testing.T, f fake, path string, store, read bool) {
	t.Helper()
	if got := AllowedFor(ctx, files, f, path); got != store {
		t.Errorf("AllowedFor(%q) = %v", path, got)
	}
	if got := LocalAllowedFor(ctx, files, f, path); got != read {
		t.Errorf("LocalAllowedFor(%q) = %v", path, got)
	}
}

func TestALocalBotReadsOnlyUnderItsOwnRootAndAnUnknownHostReadsNothing(t *testing.T) {
	cfg, other := t.TempDir(), t.TempDir()
	mkdir(t, cfg+"/projects/-w")
	mkdir(t, other+"/projects/-w")
	f := localBot("claude")
	f.claude = cfg
	allowed(t, f, cfg+"/projects/-w/s.jsonl", true, true)
	allowed(t, f, other+"/projects/-w/s.jsonl", false, false)
	f.known = false
	allowed(t, f, cfg+"/projects/-w/s.jsonl", false, false)
}

func TestARemoteBotKeepsAWellShapedPathButIsNeverOpenedLocally(t *testing.T) {
	f := fake{kind: "claude", known: true}
	allowed(t, f, "/remote/home/.claude/projects/-w/s.jsonl", true, false)
	for _, bad := range []string{"relative/s.jsonl", "/a/../b/s.jsonl", "/a/b/s.txt", "/a/b\x07/s.jsonl", "/a/.jsonl"} {
		allowed(t, f, bad, false, false)
	}
}

func TestARemoteAgyBotIsAcceptedByShapeAndNeverReadLocally(t *testing.T) {
	f := fake{kind: "agy", known: true, agyH: "/Users/m4p/.agy-"}
	p := "/Users/m4p/.agy-/.gemini/antigravity-cli/brain/u1/.system_generated/logs/s.jsonl"
	allowed(t, f, p, true, false)
	allowed(t, f, "/Users/m4p/../x.jsonl", false, false)
	f.agyH = ""
	allowed(t, f, p, true, false)
}

func TestAgyHomeIsTheBotEnvOverTheIdentityEnvOverTheHostHome(t *testing.T) {
	s := func(v string) *string { return &v }
	host := s("/Users/m4p")
	for _, c := range []struct {
		host, identity, bot *string
		want                string
	}{
		{host, nil, nil, "/Users/m4p"},
		{host, s("$HOME/.agy-"), nil, "/Users/m4p/.agy-"},
		{host, s("${HOME}/.agy-a"), nil, "/Users/m4p/.agy-a"},
		{host, s("$HOME/.agy-a"), s("$HOME/.agy-b"), "/Users/m4p/.agy-b"},
		{host, s("$HOME/.agy-a"), s("  "), "/Users/m4p/.agy-a"},
		{host, nil, s("~/.agy-c"), "/Users/m4p/.agy-c"},
		{host, s("/srv/agy"), nil, "/srv/agy"},
		{nil, nil, s("$HOME/.agy-"), ""},
		{nil, s("~/.agy-a"), nil, ""},
		{nil, nil, nil, ""},
		{nil, s("/srv/agy"), nil, ""},
	} {
		got, ok := AgyHomeFrom(c.host, c.identity, c.bot)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("AgyHomeFrom(%v,%v,%v) = %q %v", c.host, c.identity, c.bot, got, ok)
		}
	}
}

func TestAnAgyIdentityReadsOnlyUnderItsOwnHomeBrain(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	brain := "/.gemini/antigravity-cli/brain"
	leaf := "/u1/.system_generated/logs/s.jsonl"
	for _, home := range []string{"/.agy-a", "/.agy-b", ""} {
		write(t, base+home+brain+leaf, "{}\n")
	}
	write(t, outside+"/s.jsonl", "{}\n")
	symlink(t, outside, base+"/.agy-a"+brain+"/u2")
	f := localBot("agy")
	f.agyH = base + "/.agy-a"
	allowed(t, f, base+"/.agy-a"+brain+leaf, true, true)
	allowed(t, f, base+"/.agy-b"+brain+leaf, false, false)
	allowed(t, f, base+brain+leaf, false, false)
	allowed(t, f, base+"/.agy-a"+brain+"/u2/s.jsonl", false, false)
}

func TestALinkOutsideTheRootThatPointsIntoItIsRefused(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, root+"/projects/-work/s.jsonl", "{}\n")
	symlink(t, root+"/projects/-work/s.jsonl", outside+"/link.jsonl")
	symlink(t, root+"/projects", outside+"/projects")
	roots := []string{root + "/projects"}
	for _, p := range []string{outside + "/link.jsonl", outside + "/projects/-work/s.jsonl"} {
		if PathWithinRoots(ctx, files, p, roots) {
			t.Error(p)
		}
	}
}

func TestReadTailReplacesEachInvalidSubpartLikeRust(t *testing.T) {
	path := t.TempDir() + "/s.jsonl"
	write(t, path, "a\xff\xfe\xe4\xb8b")
	if got, ok := ReadTail(ctx, files, path, 100); !ok || got != "a\uFFFD\uFFFD\uFFFDb" {
		t.Fatalf("%q %v", got, ok)
	}
}

func TestPreservedNeverRead(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	for _, name := range []string{"s.jsonl.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV", "s.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV/nested/data.jsonl"} {
		p := filepath.Join(root, "cwd", name)
		write(t, p, "secret")
		if wellShaped(p) || PathWithinRoots(ctx, files, p, []string{root}) {
			t.Fatal(p)
		}
		if _, ok := ReadTail(ctx, files, p, 100); ok {
			t.Fatal("tail")
		}
		if _, err := ReadSince(ctx, files, p, 0, "test"); err == nil {
			t.Fatal("since")
		}
	}
}
