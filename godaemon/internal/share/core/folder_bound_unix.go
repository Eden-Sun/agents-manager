//go:build unix

package core

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

const (
	mdMax    = 32 * 1024
	totalMax = 96 * 1024
	memMax   = 64
)

func EnsureInbox(folder string) (*os.File, error) {
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("share folder is missing: %w", fs.ErrNotExist)
	}
	dir, err := fsbound.OpenBoundDir(folder, nil, nil)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	inbox, err := fsbound.MakeNewDir(dir, "inbox", 0o700)
	if errors.Is(err, fs.ErrExist) {
		inbox, err = fsbound.OpenDirEntry(dir, "inbox")
	}
	if err != nil {
		return nil, err
	}
	return inbox, nil
}

func Instructions(folder string) string {
	var out strings.Builder
	push := func(label, text string, truncated bool) {
		if out.Len()+len(text) > totalMax {
			out.WriteString("\n（" + label + " 太大，沒有載入）\n")
			return
		}
		out.WriteString("\n\n## " + label + "\n\n" + strings.TrimRightFunc(text, unicode.IsSpace) + "\n")
		if truncated {
			out.WriteString("（" + label + " 超過 32 KiB，只載入前面）\n")
		}
	}
	for _, parts := range [][]string{{"CLAUDE.md"}, {".claude", "CLAUDE.md"}, {"AGENTS.md"}} {
		if text, truncated, ok := readBoundMD(folder, parts); ok {
			push("資料夾的指示："+strings.Join(parts, "/"), text, truncated)
		}
	}
	for _, mem := range [][]string{{"memory"}, {".claude", "memory"}} {
		readMemoryDir(folder, mem, push)
	}
	return out.String()
}

func readBoundMD(folder string, parts []string) (string, bool, bool) {
	f, err := fsbound.OpenBoundFile(folder, parts, nil)
	if err != nil {
		return "", false, false
	}
	return readMD(f)
}

func readMemoryDir(folder string, mem []string, push func(label, text string, truncated bool)) {
	dir, err := fsbound.OpenBoundDir(folder, mem, nil)
	if err != nil {
		return
	}
	defer dir.Close()
	for _, n := range memoryFileNames(dir) {
		f, err := fsbound.OpenEntry(dir, n)
		if err != nil {
			continue
		}
		if text, truncated, ok := readMD(f); ok {
			push("記憶："+strings.Join(mem, "/")+"/"+n, text, truncated)
		}
	}
}

func memoryFileNames(dir *os.File) []string {
	var names []string
	_, err := fsbound.ReadDirBound(dir, func(e fsbound.BoundEntry) bool {
		if e.IsFile && strings.HasSuffix(e.Name, ".md") && !strings.HasPrefix(e.Name, ".") {
			names = append(names, e.Name)
		}
		return true
	})
	if err != nil {
		return nil
	}
	slices.SortFunc(names, func(a, b string) int {
		if (a == "MEMORY.md") != (b == "MEMORY.md") {
			if a == "MEMORY.md" {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	if len(names) > memMax {
		names = names[:memMax]
	}
	return names
}

func readMD(f *os.File) (string, bool, bool) {
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, mdMax+1))
	if err != nil {
		return "", false, false
	}
	truncated := len(buf) > mdMax
	if truncated {
		buf = buf[:mdMax]
	}
	text, ok := validUTF8Prefix(buf, truncated)
	if !ok || strings.TrimSpace(text) == "" {
		return "", false, false
	}
	return text, truncated, true
}

func validUTF8Prefix(b []byte, truncated bool) (string, bool) {
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			if truncated && !utf8.FullRune(b[i:]) {
				return string(b[:i]), true
			}
			return "", false
		}
		i += size
	}
	return string(b), true
}
