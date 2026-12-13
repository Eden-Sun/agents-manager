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
	return Listing{Dir: dir, Files: scan(d, now)}, true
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
	n, err := CheckDownload(f)
	return n, err == nil
}

func CheckDownload(f *os.File) (int64, error) {
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if fi.Size() > MaxBytes {
		return 0, TooLarge{Size: fi.Size()}
	}
	head := make([]byte, 64)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if contentIsWithheld(head[:n]) {
		return 0, ErrGone
	}
	return fi.Size(), nil
}

func DeleteSupported() bool {
	return deleteSupported
}

func DeleteLocal(dataDir, botID, requested string) bool {
	return deleteWith(dataDir, botID, requested, func() {})
}

func deleteWith(dataDir, botID, requested string, beforeCapture func()) bool {
	parts, ok := DeletablePath(dataDir, botID, requested)
	return ok && deleteIn(dataDir, []string{"outbox", botID}, parts, true, beforeCapture) == nil
}

func DeletablePath(dataDir, botID, requested string) ([]string, bool) {
	root, ok := DirFor(dataDir, botID)
	if !ok || !strictRelative(requested) {
		return nil, false
	}
	return safeOutboxPath(root, requested)
}

func DeleteFromOutbox(dataDir, botID string, parts []string) error {
	return deleteIn(dataDir, []string{"outbox", botID}, parts, true, func() {})
}

func DeleteAttachment(dataDir, botID, name string) error {
	return deleteIn(dataDir, []string{"attachments", botID}, []string{name}, false, func() {})
}

func deleteFailure(err error) error {
	switch {
	case fsbound.IsNotExist(err):
		return ErrGone
	case fsbound.IsInvalid(err):
		return ErrInvalid
	}
	return err
}

func deleteIn(dataDir string, prefix, parts []string, checkHead bool, beforeCapture func()) error {
	if !deleteSupported {
		return errors.ErrUnsupported
	}
	if len(parts) == 0 {
		return ErrInvalid
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return deleteFailure(err)
	}
	root, err := fsbound.OpenBoundDir(dataDir, prefix, &owner)
	if err != nil {
		return deleteFailure(err)
	}
	chain := []*os.File{root}
	defer func() {
		for _, c := range chain {
			c.Close()
		}
	}()
	for _, part := range parts[:len(parts)-1] {
		next, err := fsbound.OpenDirEntry(chain[len(chain)-1], part)
		if err != nil {
			return deleteFailure(err)
		}
		chain = append(chain, next)
		uid, err := fsbound.UIDOf(next)
		if err != nil {
			return deleteFailure(err)
		}
		if uid != owner {
			return ErrInvalid
		}
	}
	parent := chain[len(chain)-1]
	name := parts[len(parts)-1]
	file, err := fsbound.OpenEntry(parent, name)
	if err != nil {
		if fsbound.IsPermissionDenied(err) {
			return ErrInvalid
		}
		return deleteFailure(err)
	}
	defer file.Close()
	if checkHead {
		head := make([]byte, 64)
		n, err := file.ReadAt(head, 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return deleteFailure(err)
		}
		if contentIsWithheld(head[:n]) {
			return ErrInvalid
		}
	}
	if err := captureRemove(parent, name, file, beforeCapture); err != nil {
		return err
	}
	for i := len(parts) - 2; i >= 0; i-- {
		if fsbound.RemoveEmptyDir(chain[i], parts[i], chain[i+1]) != nil {
			break
		}
	}
	return nil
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

func captureRemove(parent *os.File, name string, file *os.File, beforeCapture func()) error {
	var expected unix.Stat_t
	if err := unix.Fstat(fsbound.FdOf(file), &expected); err != nil {
		return deleteFailure(err)
	}
	tmp := ".am-outbox-delete-" + db.NewULID()
	quarantine, err := fsbound.MakeNewDir(parent, tmp, 0o700)
	if err != nil {
		return deleteFailure(err)
	}
	defer func() {
		_ = fsbound.RemoveEmptyDir(parent, tmp, quarantine)
		quarantine.Close()
	}()
	const captured = "file"
	beforeCapture()
	if err := renameNoReplace(parent, name, quarantine, captured); err != nil {
		return deleteFailure(err)
	}
	matched := false
	if q, err := fsbound.OpenEntry(quarantine, captured); err == nil {
		var got unix.Stat_t
		if unix.Fstat(fsbound.FdOf(q), &got) == nil && got.Dev == expected.Dev && got.Ino == expected.Ino {
			matched = true
		}
		q.Close()
	}
	result := ErrChanged
	if matched {
		err := fsbound.UnlinkIn(quarantine, captured)
		if err == nil {
			return nil
		}
		result = deleteFailure(err)
	}
	if err := renameNoReplace(quarantine, captured, parent, name); err != nil {
		return deleteFailure(err)
	}
	return result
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
