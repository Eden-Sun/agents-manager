//go:build unix

package outbox

import (
	"errors"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

func ListExpiredLocal(dataDir, botID string, keepDays int) ([]ExpiredFile, bool) {
	if _, ok := ExpiredDirFor(dataDir, botID); !ok {
		return nil, false
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return nil, false
	}
	d, err := fsbound.OpenBoundDir(dataDir, []string{"outbox-expired", botID}, &owner)
	if err != nil {
		if fsbound.IsNotExist(err) {
			return []ExpiredFile{}, true
		}
		return nil, false
	}
	defer d.Close()
	w := &walker{}
	w.walk(d, "", 0)
	keep := int64(ExpiredKeepDaysOrDefault(keepDays)) * 86400
	files := make([]ExpiredFile, 0, len(w.files))
	for _, f := range w.files {
		files = append(files, ExpiredFile{Name: f.name, Size: f.size, ExpiredAt: f.landed, DeleteAt: f.landed + keep})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].ExpiredAt != files[j].ExpiredAt {
			return files[i].ExpiredAt > files[j].ExpiredAt
		}
		return files[i].Name < files[j].Name
	})
	if len(files) > MaxEntries {
		files = files[:MaxEntries]
	}
	return files, true
}

func restoredCandidate(name string, n int) string {
	if n < 2 {
		return name
	}
	stem, ext := name, ""
	if i := strings.LastIndex(name, "."); i > 0 {
		stem, ext = name[:i], name[i:]
	}
	return stem + " (" + strconv.Itoa(n) + ")" + ext
}

func RestoreExpiredLocal(dataDir, botID, requested string) (string, error) {
	expRoot, ok := ExpiredDirFor(dataDir, botID)
	if !ok || !strictRelative(requested) {
		return "", ErrInvalid
	}
	parts, ok := safeOutboxPath(expRoot, requested)
	if !ok {
		return "", ErrInvalid
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return "", deleteFailure(err)
	}
	root, err := fsbound.OpenBoundDir(dataDir, []string{"outbox-expired", botID}, &owner)
	if err != nil {
		return "", deleteFailure(err)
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
			return "", deleteFailure(err)
		}
		chain = append(chain, next)
		uid, err := fsbound.UIDOf(next)
		if err != nil {
			return "", deleteFailure(err)
		}
		if uid != owner {
			return "", ErrInvalid
		}
	}
	parent := chain[len(chain)-1]
	name := parts[len(parts)-1]
	file, err := fsbound.OpenEntry(parent, name)
	if err != nil {
		if fsbound.IsPermissionDenied(err) {
			return "", ErrInvalid
		}
		return "", deleteFailure(err)
	}
	var before unix.Stat_t
	if err := unix.Fstat(fsbound.FdOf(file), &before); err != nil {
		file.Close()
		return "", deleteFailure(err)
	}
	head := make([]byte, 64)
	n, rerr := file.ReadAt(head, 0)
	file.Close()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return "", deleteFailure(rerr)
	}
	if contentIsWithheld(head[:n]) {
		return "", ErrInvalid
	}
	liveParts := append([]string{"outbox", botID}, parts[:len(parts)-1]...)
	liveParent, err := fsbound.CreatePrivateBoundDirs(dataDir, liveParts)
	if err != nil {
		return "", deleteFailure(err)
	}
	defer liveParent.Close()
	cand := name
	for k := 2; ; k++ {
		err = renameNoReplace(parent, name, liveParent, cand)
		if err == nil {
			break
		}
		if errors.Is(err, unix.EEXIST) {
			if k > 1000 {
				return "", ErrChanged
			}
			cand = restoredCandidate(name, k)
			continue
		}
		return "", deleteFailure(err)
	}
	moved, err := fsbound.OpenEntry(liveParent, cand)
	if err != nil {
		return "", deleteFailure(err)
	}
	var after unix.Stat_t
	if err := unix.Fstat(fsbound.FdOf(moved), &after); err != nil || after.Dev != before.Dev || after.Ino != before.Ino {
		moved.Close()
		_ = fsbound.UnlinkIn(liveParent, cand)
		return "", ErrChanged
	}
	if err := unix.Fchmod(fsbound.FdOf(moved), 0o600); err != nil {
		moved.Close()
		return "", deleteFailure(err)
	}
	if err := touchFileNow(liveParent, cand, moved); err != nil {
		moved.Close()
		return "", deleteFailure(err)
	}
	moved.Close()
	for i := len(parts) - 2; i >= 0; i-- {
		if fsbound.RemoveEmptyDir(chain[i], parts[i], chain[i+1]) != nil {
			break
		}
	}
	restored := append(append([]string{}, parts[:len(parts)-1]...), cand)
	return strings.Join(restored, "/"), nil
}
