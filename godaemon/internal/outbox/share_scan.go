//go:build unix

package outbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

type ShareEntry struct {
	Name     string
	Size     uint64
	Modified int64
	Version  string
	landed   int64
}

func ScanChecked(dir *os.File) ([]ShareEntry, bool) {
	var files []ShareEntry
	seen := 0
	failed := false
	_, err := fsbound.ReadDirBound(dir, func(e fsbound.BoundEntry) bool {
		seen++
		if seen > walkMaxEntries {
			return false
		}
		if withheldName(asciiLower(e.Name)) || !e.IsFile || !utf8.ValidString(e.Name) {
			return true
		}
		version, withheld, ok := shareHead(dir, e.Name)
		if !ok {
			failed = true
			return false
		}
		if withheld {
			return true
		}
		modified := e.Modified.Unix()
		landed := modified
		if c := e.Changed.Unix(); c > landed {
			landed = c
		}
		files = append(files, ShareEntry{Name: e.Name, Size: uint64(e.Size), Modified: modified, Version: version, landed: landed})
		return true
	})
	if err != nil || failed {
		return nil, false
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].landed != files[j].landed {
			return files[i].landed > files[j].landed
		}
		return files[i].Name < files[j].Name
	})
	if len(files) > MaxEntries {
		files = files[:MaxEntries]
	}
	return files, true
}

func shareHead(dir *os.File, name string) (string, bool, bool) {
	f, err := fsbound.OpenEntry(dir, name)
	if err != nil {
		return "", false, false
	}
	defer f.Close()
	head := make([]byte, 64)
	n, err := f.Read(head)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, false
	}
	var st unix.Stat_t
	if err := unix.Fstat(fsbound.FdOf(f), &st); err != nil {
		return "", false, false
	}
	version := fmt.Sprintf("%x-%x-%x-%x", uint64(st.Ino), uint64(st.Size),
		st.Mtim.Sec*1_000_000_000+st.Mtim.Nsec, st.Ctim.Sec*1_000_000_000+st.Ctim.Nsec)
	return version, contentIsWithheld(head[:n]), true
}

func OpenShareDir(dataDir, botID string) (*os.File, bool, error) {
	d, err := OpenTrustedDir(dataDir, botID)
	if err != nil {
		if fsbound.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return d, true, nil
}
