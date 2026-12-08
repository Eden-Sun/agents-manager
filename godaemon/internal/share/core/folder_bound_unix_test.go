//go:build unix

package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestInstructionsLoadMDAndMemoryButNeverFollowSymlinksOut(t *testing.T) {
	f := t.TempDir()
	mustWrite(t, filepath.Join(f, "CLAUDE.md"), "codeword PELICAN")
	mustWrite(t, filepath.Join(f, "AGENTS.md"), "codeword WALRUS")
	mustMkdir(t, filepath.Join(f, ".claude", "memory"))
	mustWrite(t, filepath.Join(f, ".claude", "memory", "MEMORY.md"), "- [color](color.md)")
	mustWrite(t, filepath.Join(f, ".claude", "memory", "color.md"), "favorite color TEAL")
	mustMkdir(t, filepath.Join(f, "memory"))
	mustWrite(t, filepath.Join(f, "memory", "MEMORY.md"), "- [bird](bird.md)")
	mustWrite(t, filepath.Join(f, "memory", "bird.md"), "remember PUFFIN")
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "ui-token"), "SECRET-TOKEN")
	mustSymlink(t, filepath.Join(outside, "ui-token"), filepath.Join(f, ".claude", "CLAUDE.md"))
	mustSymlink(t, filepath.Join(outside, "ui-token"), filepath.Join(f, ".claude", "memory", "leak.md"))

	text := Instructions(f)
	for _, want := range []string{"PELICAN", "WALRUS", "TEAL", "PUFFIN", "MEMORY.md"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%s 不在：%s", want, text)
		}
	}
	if strings.Contains(text, "超過 32 KiB") {
		t.Fatalf("小檔不應有截斷註記：%s", text)
	}
	if strings.Contains(text, "SECRET-TOKEN") {
		t.Fatalf("符號連結指到外面的不能讀：%s", text)
	}
	if strings.Index(text, "MEMORY.md") > strings.Index(text, "color.md") {
		t.Fatalf("索引在前：%s", text)
	}
}

func TestOversizedInstructionAndMemoryFilesLoadTheirFirst32kWithANote(t *testing.T) {
	f := t.TempDir()
	mustWrite(t, filepath.Join(f, "CLAUDE.md"), "codeword PELICAN\n\n"+strings.Repeat("指", 20_000))
	mustMkdir(t, filepath.Join(f, "memory"))
	mustWrite(t, filepath.Join(f, "memory", "big.md"), "remember PUFFIN\n"+strings.Repeat("記", 20_000))
	if err := os.WriteFile(filepath.Join(f, "memory", "bin.md"), []byte{0xff, 0xfe, 'X', '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}

	text := Instructions(f)
	if !strings.Contains(text, "PELICAN") {
		t.Fatal("指示檔前段要載入")
	}
	if !strings.Contains(text, "PUFFIN") {
		t.Fatal("記憶檔前段要載入")
	}
	if !strings.Contains(text, "資料夾的指示：CLAUDE.md 超過 32 KiB") {
		t.Fatal("指示檔要註明截斷")
	}
	if !strings.Contains(text, "記憶：memory/big.md 超過 32 KiB") {
		t.Fatal("記憶檔要註明截斷")
	}
	if strings.ContainsRune(text, utf8.RuneError) {
		t.Fatal("截斷要停在完整 UTF-8 字元")
	}
	if strings.Contains(text, "bin.md") {
		t.Fatal("非 UTF-8 檔案不應載入")
	}
}

func TestEnsureInboxNormalAndFolderMissing(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "site")
	mustMkdir(t, folder)

	inbox, err := EnsureInbox(folder)
	if err != nil {
		t.Fatal(err)
	}
	inbox.Close()
	st, err := os.Stat(filepath.Join(folder, "inbox"))
	if err != nil || !st.IsDir() {
		t.Fatalf("inbox not created: %v", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("inbox must be private, got %v", st.Mode().Perm())
	}
	if _, err := EnsureInbox(folder); err != nil {
		t.Fatalf("existing inbox must be reused: %v", err)
	}

	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureInbox(folder); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing folder must not be recreated, got %v", err)
	}
}

func TestEnsureInboxSymlinkIsUntrusted(t *testing.T) {
	folder := t.TempDir()
	outside := t.TempDir()
	mustSymlink(t, outside, filepath.Join(folder, "inbox"))

	if _, err := EnsureInbox(folder); err == nil {
		t.Fatal("a symlinked inbox must be refused")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("nothing may be written through the symlink: %v %v", entries, err)
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
