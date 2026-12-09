package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
)

func remoteSite() Site {
	return Site{Host: "m4p-test", Exec: fakeExec{}}
}

func TestRemoteClaudeReadsTheSameFilesAsTheScriptAndRefusesSymlinksAndHardlinks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg")
	cwrite(t, filepath.Join(cfg, "projects", "-cwd", claudeSID+".jsonl"), "REMOTE-OK")
	site := remoteSite()

	p, body, ok, err := ClaudeTail(ctx, site, []string{cfg}, claudeSID, "")
	if err != nil || !ok || body != "REMOTE-OK" || p != filepath.Join(cfg, "projects", "-cwd", claudeSID+".jsonl") {
		t.Fatalf("scan: %q %q %v %v", p, body, ok, err)
	}
	rec := filepath.Join(cfg, "projects", "-cwd", claudeSID+".jsonl")
	if _, body, ok, err := ClaudeTail(ctx, site, []string{cfg + "/"}, claudeSID, rec); err != nil || !ok || body != "REMOTE-OK" {
		t.Fatalf("recorded with a trailing slash on the root: %q %v %v", body, ok, err)
	}

	outside := filepath.Join(dir, "outside")
	cwrite(t, filepath.Join(outside, claudeSID+".jsonl"), "OUTSIDE")

	linkCfg := filepath.Join(dir, "link-cfg")
	if err := os.Symlink(cfg, linkCfg); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{linkCfg}, claudeSID, ""); ok {
		t.Fatal("symlinked config dir must be refused on the remote path")
	}
	linkAbove := filepath.Join(dir, "link-above")
	if err := os.Symlink(dir, linkAbove); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{filepath.Join(linkAbove, "cfg")}, claudeSID, ""); ok {
		t.Fatal("a symlink in the root path above the config dir must be refused on the remote path")
	}

	projects := filepath.Join(cfg, "projects")
	moved := filepath.Join(dir, "projects-real")
	if err := os.Rename(projects, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, projects); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{cfg}, claudeSID, ""); ok {
		t.Fatal("symlinked projects dir must be refused on the remote path")
	}
	if err := os.Remove(projects); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, projects); err != nil {
		t.Fatal(err)
	}

	cwdLink := filepath.Join(projects, "-escape")
	if err := os.Symlink(outside, cwdLink); err != nil {
		t.Fatal(err)
	}
	if _, body, ok, _ := ClaudeTail(ctx, site, []string{cfg}, claudeSID, ""); !ok || body != "REMOTE-OK" {
		t.Fatalf("cwd symlink escaping the root must not be scanned on the remote path: %q %v", body, ok)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{cfg}, claudeSID, filepath.Join(cwdLink, claudeSID+".jsonl")); ok {
		t.Fatal("recorded path through a cwd symlink must be refused on the remote path")
	}
	if err := os.Remove(cwdLink); err != nil {
		t.Fatal(err)
	}

	transcript := filepath.Join(projects, "-cwd", claudeSID+".jsonl")
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, claudeSID+".jsonl"), transcript); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{cfg}, claudeSID, ""); ok {
		t.Fatal("file symlink must be refused on the remote path")
	}
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(outside, claudeSID+".jsonl"), transcript); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{cfg}, claudeSID, ""); ok {
		t.Fatal("hardlinked transcript must be refused on the remote path")
	}
}

func TestRemoteAgyTailRefusesSymlinkAndHardlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	cwrite(t, real, "AGY-TAIL")
	site := remoteSite()
	ctx := context.Background()
	if body, ok := site.Tail(ctx, real, 1024); !ok || body != "AGY-TAIL" {
		t.Fatalf("plain remote tail: %q %v", body, ok)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, ok := site.Tail(ctx, link, 1024); ok {
		t.Fatal("remote tail must refuse a symlink")
	}
	hard := filepath.Join(dir, "hard.jsonl")
	if err := os.Link(real, hard); err != nil {
		t.Fatal(err)
	}
	if _, ok := site.Tail(ctx, hard, 1024); ok {
		t.Fatal("remote tail must refuse a hardlink (nlink > 1)")
	}
}

var _ = hostexec.LocalHost
