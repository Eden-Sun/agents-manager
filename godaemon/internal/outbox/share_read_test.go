//go:build unix

package outbox

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func shareDir(t *testing.T) (string, string) {
	t.Helper()
	data, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "outbox", "01BOT")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return data, dir
}

func TestShareFileReadWithLimitReadsOneTopLevelFile(t *testing.T) {
	data, dir := shareDir(t)
	if err := os.WriteFile(filepath.Join(dir, "card.svg"), []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ShareFileReadWithLimit(data, "01BOT", "card.svg", 100)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "card.svg"))
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if got.Name != "card.svg" || string(got.Data) != "<svg/>" || got.Ino != uint64(st.Ino) || got.MtimeNS != fi.ModTime().UnixNano() || got.CtimeNS == 0 {
		t.Fatalf("%+v", got)
	}
	if got, err := ShareFileReadWithLimit(data, "01BOT", filepath.Join(dir, "card.svg"), 100); err != nil || got.Name != "card.svg" {
		t.Fatalf("an absolute path inside the outbox works too: %v", err)
	}
}

func TestShareFileReadWithLimitRefuses(t *testing.T) {
	data, dir := shareDir(t)
	write := func(rel string, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("big.svg", "0123456789")
	write("sub/a.svg", "<svg/>")
	write("key.svg", "-----BEGIN OPENSSH PRIVATE KEY-----\n")
	write(".hidden.svg", "<svg/>")
	outside := filepath.Join(data, "secret.svg")
	if err := os.WriteFile(outside, []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.svg")); err != nil {
		t.Fatal(err)
	}
	write("hard-src.svg", "<svg/>")
	if err := os.Link(filepath.Join(dir, "hard-src.svg"), filepath.Join(dir, "hard.svg")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		bot, name string
		max       uint64
		want      error
	}{
		{"01BOT", "big.svg", 9, ErrShareTooLarge},
		{"01BOT", "sub/a.svg", 100, ErrShareNotFound},
		{"01BOT", "key.svg", 100, ErrShareNotFound},
		{"01BOT", ".hidden.svg", 100, ErrShareNotFound},
		{"01BOT", "../secret.svg", 100, ErrShareNotFound},
		{"01BOT", outside, 100, ErrShareNotFound},
		{"01BOT", "missing.svg", 100, ErrShareNotFound},
		{"01BOT", "", 100, ErrShareNotFound},
		{"../x", "big.svg", 100, ErrShareNotFound},
	}
	for _, c := range cases {
		if _, err := ShareFileReadWithLimit(data, c.bot, c.name, c.max); !errors.Is(err, c.want) {
			t.Fatalf("%s/%s: %v, want %v", c.bot, c.name, err, c.want)
		}
	}
	for _, name := range []string{"link.svg", "hard.svg"} {
		if _, err := ShareFileReadWithLimit(data, "01BOT", name, 100); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	if _, err := ShareFileReadWithLimit(data, "01BOT", "big.svg", 10); err != nil {
		t.Fatalf("exactly at the limit is fine: %v", err)
	}
}
