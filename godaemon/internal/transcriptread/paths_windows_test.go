package transcriptread

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalTranscriptRequiresAnAbsolutePathOnTheTrustedDrive(t *testing.T) {
	cfg := t.TempDir()
	f := localBot("claude")
	f.claude = cfg
	root := filepath.Join(cfg, "projects")
	path := filepath.Join(root, "-work", "s.jsonl")
	write(t, path, "{}\n")
	allowed(t, f, path, true, true)
	allowed(t, f, filepath.ToSlash(path), true, true)
	allowed(t, f, filepath.Join(root, "-work", "pending.jsonl"), true, true)
	for _, bad := range []string{
		path[2:], path[:2] + path[3:],
		root + `\-work\..\-work\s.jsonl`,
		root + `\s.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV\s.jsonl`,
		path + ":stream.jsonl",
	} {
		allowed(t, f, bad, false, false)
	}
	if under(`D:\projects\s.jsonl`, `C:\projects`) {
		t.Fatal("accepted another drive")
	}
	f.local = false
	allowed(t, f, path, false, false)
	allowed(t, f, "/remote/projects/-work/s.jsonl", true, false)
}

func TestWindowsTranscriptRootsIgnoreCaseButRefuseJunctionEscapes(t *testing.T) {
	cfg := t.TempDir()
	f := localBot("claude")
	f.claude = cfg
	root := filepath.Join(cfg, "projects")
	path := filepath.Join(root, "-work", "s.jsonl")
	write(t, path, "{}\n")
	allowed(t, f, strings.ToLower(path), true, true)
	allowed(t, f, strings.ToLower(path[:1])+path[1:], true, true)
	allowed(t, f, strings.ToUpper(path[:1])+strings.ToLower(path[1:]), true, true)

	outside := t.TempDir()
	write(t, filepath.Join(outside, "s.jsonl"), "{}\n")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "-evil"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	allowed(t, f, filepath.Join(root, "-evil", "s.jsonl"), false, false)
	allowed(t, f, filepath.Join(root, "-evil", "new.jsonl"), false, false)
}
