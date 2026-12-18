//go:build unix

package transcriptstage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func realDir(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

func IsClaudeTranscript(src string) bool {
	cwdDir := filepath.Dir(src)
	projects := filepath.Dir(cwdDir)
	if transcriptread.Preserved(src) || !jsonl(src) || climbs(src) || filepath.Base(projects) != "projects" || !realDir(projects) || !realDir(cwdDir) {
		return false
	}
	var st unix.Stat_t
	return unix.Lstat(src, &st) == nil && uint32(st.Mode)&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1
}

func isPrefixOf(a, b *os.File) (bool, error) {
	ba, bb := make([]byte, 64*1024), make([]byte, 64*1024)
	for off := int64(0); ; {
		n, err := a.ReadAt(ba, off)
		if n == 0 {
			if err == nil || errors.Is(err, io.EOF) {
				return true, nil
			}
			return false, err
		}
		got, err := b.ReadAt(bb[:n], off)
		if got < n {
			if errors.Is(err, io.EOF) {
				return false, nil
			}
			return false, err
		}
		if !bytes.Equal(ba[:n], bb[:n]) {
			return false, nil
		}
		off += int64(n)
	}
}

func projectsParts(dir string) (string, []string, error) {
	projects := filepath.Dir(dir)
	if filepath.Base(projects) != "projects" {
		return "", nil, errors.New("destination is not a Claude projects directory")
	}
	config := filepath.Dir(projects)
	if config == projects {
		return "", nil, errors.New("destination projects directory has no account root")
	}
	return config, []string{"projects", filepath.Base(dir)}, nil
}

func writeNew(dir *os.File, name string, from io.Reader) error {
	out, err := fsbound.CreateNewFileIn(dir, name, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, from)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

var stageTempWritten = func() {}

func StageFile(src, destDir, name string) (Staged, error) {
	if !IsClaudeTranscript(src) {
		return Staged{}, errors.New("source is not a real Claude transcript")
	}
	config, parts, err := projectsParts(destDir)
	if err != nil {
		return Staged{}, err
	}
	dir, err := fsbound.CreatePrivateBoundDirs(config, parts)
	if err != nil {
		return Staged{}, err
	}
	defer dir.Close()
	from, err := localfs.OpenRegularFile(src)
	if err != nil {
		return Staged{}, err
	}
	defer from.Close()

	preserve, replace := false, false
	existing, err := fsbound.OpenEntry(dir, name)
	switch {
	case err == nil:
		defer existing.Close()
		done, keep, err := compare(from, existing)
		if err != nil || done != Copied {
			return Staged{Outcome: done}, err
		}
		preserve, replace = keep, true
	case !fsbound.IsNotExist(err):
		return Staged{}, err
	}

	tmp := "." + name + ".stage-" + db.NewULID()
	if err := writeNew(dir, tmp, from); err != nil {
		_ = fsbound.UnlinkIn(dir, tmp)
		return Staged{}, err
	}
	stageTempWritten()
	out := Staged{Outcome: Copied}
	backup := ""
	if replace {
		backup = ".stage-old-" + db.NewULID()
		if preserve {
			backup = fmt.Sprintf("%s.replaced-%d-%s", name, time.Now().UnixMilli(), db.NewULID())
		}
		if err := fsbound.RenameIn(dir, name, backup); err != nil {
			_ = fsbound.UnlinkIn(dir, tmp)
			if fsbound.IsNotExist(err) {
				return StageFile(src, destDir, name)
			}
			return Staged{}, err
		}
		if preserve {
			out = Staged{Outcome: Diverged, SetAside: filepath.Join(destDir, backup)}
		}
	}
	if err := fsbound.RenameNoreplaceIn(dir, tmp, name); err != nil {
		if errors.Is(err, unix.EEXIST) {
			_ = fsbound.UnlinkIn(dir, tmp)
			again, rerr := StageFile(src, destDir, name)
			if rerr == nil && backup != "" && !preserve {
				if err := fsbound.UnlinkIn(dir, backup); err != nil {
					return Staged{}, err
				}
			}
			return again, rerr
		}
		if backup != "" {
			if err := fsbound.RenameNoreplaceIn(dir, backup, name); err == nil {
				_ = fsbound.UnlinkIn(dir, backup)
			}
		}
		_ = fsbound.UnlinkIn(dir, tmp)
		return Staged{}, err
	}
	if backup != "" && !preserve {
		if err := fsbound.UnlinkIn(dir, backup); err != nil {
			return Staged{}, err
		}
	}
	return out, nil
}

func compare(from, existing *os.File) (Outcome, bool, error) {
	var sm, dm unix.Stat_t
	if err := unix.Fstat(fsbound.FdOf(from), &sm); err != nil {
		return Copied, false, err
	}
	if err := unix.Fstat(fsbound.FdOf(existing), &dm); err != nil {
		return Copied, false, err
	}
	if sm.Dev == dm.Dev && sm.Ino == dm.Ino {
		return Unchanged, false, nil
	}
	if dm.Size >= sm.Size {
		same, err := isPrefixOf(from, existing)
		switch {
		case err != nil:
			return Copied, false, err
		case same && dm.Size == sm.Size:
			return Unchanged, false, nil
		case same:
			return KeptLongerDestination, false, nil
		}
		return Copied, true, nil
	}
	older, err := isPrefixOf(existing, from)
	return Copied, !older, err
}

func companionParts(path string) (string, []string, error) {
	config, parts, err := projectsParts(filepath.Dir(path))
	if err != nil {
		return "", nil, err
	}
	return config, append(parts, filepath.Base(path)), nil
}

func CopyDirPrivate(src, dest string) error {
	if !realDir(src) {
		return errors.New("companion source is not a real directory")
	}
	srcConfig, srcParts, err := companionParts(src)
	if err != nil {
		return err
	}
	destConfig, destParts, err := companionParts(dest)
	if err != nil {
		return err
	}
	from, err := fsbound.OpenBoundDir(srcConfig, srcParts, nil)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := fsbound.CreatePrivateBoundDirs(destConfig, destParts)
	if err != nil {
		return err
	}
	defer to.Close()
	return CopyBoundDir(from, to)
}

func CopyBoundDir(src, dest *os.File) error {
	var entries []fsbound.BoundEntry
	if _, err := fsbound.ReadDirBound(src, func(e fsbound.BoundEntry) bool {
		entries = append(entries, e)
		return true
	}); err != nil {
		return err
	}
	for _, e := range entries {
		var err error
		switch {
		case e.IsDir:
			err = copyChildDir(src, dest, e.Name)
		case e.IsFile:
			err = copyChildFile(src, dest, e.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func copyChildDir(src, dest *os.File, name string) error {
	from, err := fsbound.OpenDirEntry(src, name)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := fsbound.CreateDirEntry(dest, name, 0o700)
	if err != nil {
		return err
	}
	defer to.Close()
	return CopyBoundDir(from, to)
}

func copyChildFile(src, dest *os.File, name string) error {
	from, err := fsbound.OpenEntry(src, name)
	if err != nil {
		return err
	}
	defer from.Close()
	tmp := "." + name + ".stage-" + db.NewULID()
	err = writeNew(dest, tmp, from)
	if err == nil {
		err = fsbound.RenameNoreplaceIn(dest, tmp, name)
	}
	if err != nil {
		_ = fsbound.UnlinkIn(dest, tmp)
	}
	return err
}
