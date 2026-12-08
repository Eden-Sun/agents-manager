//go:build unix

package outbox

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

func ListLocal(dataDir, botID string, now int64) (Listing, bool) {
	dir, ok := DirFor(dataDir, botID)
	if !ok {
		return Listing{}, false
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return Listing{}, false
	}
	d, err := fsbound.OpenBoundDir(dataDir, []string{"outbox", botID}, &owner)
	if err != nil {
		if fsbound.IsNotExist(err) {
			return Listing{Dir: dir, Files: []map[string]any{}}, true
		}
		return Listing{}, false
	}
	defer d.Close()
	files, ok := scan(d, now)
	if !ok {
		return Listing{}, false
	}
	return Listing{Dir: dir, Files: files}, true
}

func statUID(path string) (uint32, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, err
	}
	return st.Uid, nil
}

func OpenDownload(dataDir, botID, requested string) (*os.File, string, bool) {
	root, ok := DirFor(dataDir, botID)
	if !ok {
		return nil, "", false
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return nil, "", false
	}
	parts, ok := safeOutboxPath(root, requested)
	if !ok {
		return nil, "", false
	}
	f, err := fsbound.OpenBoundFile(dataDir, append([]string{"outbox", botID}, parts...), &owner)
	if err != nil {
		return nil, "", false
	}
	return f, parts[len(parts)-1], true
}

func DownloadSize(f *os.File) (int64, bool) {
	fi, err := f.Stat()
	if err != nil || fi.Size() > MaxBytes {
		return 0, false
	}
	head := make([]byte, 64)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, false
	}
	if contentIsWithheld(head[:n]) {
		return 0, false
	}
	return fi.Size(), true
}

func DeleteSupported() bool {
	return deleteSupported
}

func DeleteLocal(dataDir, botID, requested string) bool {
	return deleteWith(dataDir, botID, requested, func() {})
}

func deleteWith(dataDir, botID, requested string, beforeCapture func()) bool {
	if !deleteSupported || !strictRelative(requested) {
		return false
	}
	root, ok := DirFor(dataDir, botID)
	if !ok {
		return false
	}
	parts, ok := safeOutboxPath(root, requested)
	if !ok {
		return false
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return false
	}
	chain := []*os.File{}
	root2, err := fsbound.OpenBoundDir(dataDir, []string{"outbox", botID}, &owner)
	if err != nil {
		return false
	}
	chain = append(chain, root2)
	defer func() {
		for _, c := range chain {
			c.Close()
		}
	}()
	for _, part := range parts[:len(parts)-1] {
		next, err := fsbound.OpenDirEntry(chain[len(chain)-1], part)
		if err != nil {
			return false
		}
		uid, err := fsbound.UIDOf(next)
		if err != nil || uid != owner {
			next.Close()
			return false
		}
		chain = append(chain, next)
	}
	parent := chain[len(chain)-1]
	name := parts[len(parts)-1]
	file, err := fsbound.OpenEntry(parent, name)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, 64)
	n, err := file.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	if contentIsWithheld(head[:n]) {
		return false
	}
	if !captureRemove(parent, name, file, beforeCapture) {
		return false
	}
	for i := len(parts) - 2; i >= 0; i-- {
		if fsbound.RemoveEmptyDir(chain[i], parts[i], chain[i+1]) != nil {
			break
		}
	}
	return true
}

func strictRelative(requested string) bool {
	if strings.HasPrefix(requested, "/") {
		return false
	}
	for _, part := range strings.Split(requested, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func captureRemove(parent *os.File, name string, file *os.File, beforeCapture func()) bool {
	var expected unix.Stat_t
	if unix.Fstat(fsbound.FdOf(file), &expected) != nil {
		return false
	}
	tmp := ".am-outbox-delete-" + db.NewULID()
	quarantine, err := fsbound.MakeNewDir(parent, tmp, 0o700)
	if err != nil {
		return false
	}
	defer func() {
		_ = fsbound.RemoveEmptyDir(parent, tmp, quarantine)
		quarantine.Close()
	}()
	const captured = "file"
	beforeCapture()
	if renameNoReplace(parent, name, quarantine, captured) != nil {
		return false
	}
	matched := false
	if q, err := fsbound.OpenEntry(quarantine, captured); err == nil {
		var got unix.Stat_t
		if unix.Fstat(fsbound.FdOf(q), &got) == nil && got.Dev == expected.Dev && got.Ino == expected.Ino {
			matched = true
		}
		q.Close()
	}
	if matched && fsbound.UnlinkIn(quarantine, captured) == nil {
		return true
	}
	_ = renameNoReplace(quarantine, captured, parent, name)
	return false
}

func ResolveImage(projectPath, cwd, requested string) (*os.File, string, bool) {
	root, err := filepath.EvalSymlinks(projectPath)
	if err != nil {
		return nil, "", false
	}
	realCwd := ""
	if cwd != "" {
		if c, err := filepath.EvalSymlinks(cwd); err == nil {
			realCwd = c
		}
	}
	requested = strings.TrimPrefix(strings.TrimSpace(requested), "file://")
	if requested == "" {
		return nil, "", false
	}
	spellings := []string{requested}
	if dec, ok := percentDecode(requested); ok && dec != requested {
		spellings = append(spellings, dec)
	}
	for _, spelled := range spellings {
		for _, chain := range imageChains(root, realCwd, spelled) {
			name := chain[len(chain)-1]
			mime, ok := imageMime(name)
			if !ok {
				continue
			}
			f, err := fsbound.OpenBoundFile(root, chain, nil)
			if err != nil {
				continue
			}
			return f, mime, true
		}
	}
	return nil, "", false
}

func imageChains(root, cwd, spelled string) [][]string {
	if strings.HasPrefix(spelled, "/") {
		if !strings.HasPrefix(spelled, root+"/") {
			return nil
		}
		parts, ok := safeComponents(spelled[len(root)+1:])
		if !ok {
			return nil
		}
		return [][]string{parts}
	}
	own, ok := safeComponents(spelled)
	if !ok {
		return nil
	}
	var chains [][]string
	if cwd != "" && strings.HasPrefix(cwd, root+"/") {
		if cwdRel, ok := safeComponents(cwd[len(root)+1:]); ok {
			chains = append(chains, append(append([]string{}, cwdRel...), own...))
		}
	}
	return append(chains, own)
}

func ReadImage(f *os.File) ([]byte, bool) {
	return readCapped(f, MaxImageBytes)
}

func readCapped(r io.Reader, limit int64) ([]byte, bool) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, false
	}
	return data, true
}
