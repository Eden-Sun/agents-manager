package transcriptread

import (
	"path/filepath"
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
