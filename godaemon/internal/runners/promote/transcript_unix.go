//go:build unix

package promote

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptstage"
)

type FileVersion struct {
	Identity  FileIdentity
	Len       int64
	Mtime     int64
	MtimeNsec int64
	Ctime     int64
	CtimeNsec int64
}

func fileIdentity(f *os.File) (FileIdentity, error) {
	st, err := f.Stat()
	if err != nil {
		return FileIdentity{}, err
	}
	s := st.Sys().(*syscall.Stat_t)
	return FileIdentity{Dev: uint64(s.Dev), Ino: uint64(s.Ino)}, nil
}

func fileVersion(f *os.File) (FileVersion, error) {
	var s syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &s); err != nil {
		return FileVersion{}, err
	}
	mt, ct := statTimes(&s)
	return FileVersion{
		Identity: FileIdentity{Dev: uint64(s.Dev), Ino: uint64(s.Ino)},
		Len:      s.Size,
		Mtime:    mt.Sec, MtimeNsec: mt.Nsec,
		Ctime: ct.Sec, CtimeNsec: ct.Nsec,
	}, nil
}

func ValidateCompleteTranscript(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return errors.New("empty Claude transcript")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 && errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(line) == 0 || line[len(line)-1] != '\n' {
			return errors.New("transcript ends with an incomplete JSONL record")
		}
		line = line[:len(line)-1]
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) > 0 {
			var record any
			if err := serdejson.Unmarshal(line, &record); err != nil {
				return fmt.Errorf("incomplete JSONL record: %w", err)
			}
		}
	}
}

func copyErr(e error) error {
	return refuse("transcript_copy_failed", map[string]any{"message": e.Error()})
}

func transcriptParts(path string) (config string, parts []string, err error) {
	cwd := filepath.Dir(path)
	projects := filepath.Dir(cwd)
	if filepath.Base(projects) != "projects" {
		return "", nil, errors.New("目的目錄不是 projects/<cwd>")
	}
	config = filepath.Dir(projects)
	if config == projects {
		return "", nil, errors.New("目的 projects 沒有帳號根目錄")
	}
	return config, []string{"projects", filepath.Base(cwd)}, nil
}

func (staged *Staged) stage(sessionID string) error {
	src, dest := staged.Source, staged.Dest
	if sessionID == "" || !validSessionID(sessionID) || filepath.Base(src) != sessionID+".jsonl" {
		return copyErr(errors.New("invalid promote session"))
	}
	if !transcriptstage.IsClaudeTranscript(src) {
		return refuse("transcript_copy_failed", map[string]any{"message": "來源不是 projects/<cwd>/<id>.jsonl 的一般檔"})
	}
	config, parts, err := transcriptParts(dest)
	if err != nil {
		return refuse("transcript_copy_failed", map[string]any{"message": err.Error()})
	}
	destFd, err := fsbound.CreatePrivateBoundDirs(config, parts)
	if err != nil {
		return copyErr(err)
	}
	defer destFd.Close()
	from, err := localfs.OpenRegularFile(src)
	if err != nil {
		return copyErr(err)
	}
	defer from.Close()
	sid, err := fileIdentity(from)
	if err != nil {
		return copyErr(err)
	}
	staged.SourceIdentity = &sid
	destName := filepath.Base(dest)
	existing, err := fsbound.OpenEntry(destFd, destName)
	switch {
	case err == nil:
		defer existing.Close()
		sm, err := from.Stat()
		if err != nil {
			return copyErr(err)
		}
		dm, err := existing.Stat()
		if err != nil {
			return copyErr(err)
		}
		did, err := fileIdentity(existing)
		if err != nil {
			return copyErr(err)
		}
		if did == sid {
			return nil
		}
		if sm.Size() == dm.Size() {
			ok, err := transcriptstage.IsPrefixOf(from, existing)
			if err != nil {
				return copyErr(err)
			}
			if ok {
				return nil
			}
		}
		return refuse("transcript_exists", map[string]any{"path": dest})
	case !fsbound.IsNotExist(err):
		return copyErr(err)
	}
	tmp := staged.plan(dest)
	to, err := fsbound.CreateNewFileIn(destFd, tmp, 0o600)
	if err != nil {
		return copyErr(err)
	}
	defer to.Close()
	did, err := fileIdentity(to)
	if err != nil {
		return copyErr(err)
	}
	staged.DestIdentity = &did
	staged.Created = append(staged.Created, dest)
	if err = staged.record("staging"); err != nil {
		return err
	}
	if _, err = io.Copy(to, io.NewSectionReader(from, 0, 1<<62)); err != nil {
		return copyErr(err)
	}
	if err = to.Sync(); err != nil {
		return copyErr(err)
	}
	if err = publish(destFd, tmp, destName, did, false); err != nil {
		if errors.Is(err, os.ErrExist) {
			return refuse("transcript_exists", map[string]any{"path": dest})
		}
		return copyErr(err)
	}
	side := strings.TrimSuffix(src, ".jsonl")
	if info, e := os.Lstat(side); e != nil || !info.IsDir() {
		return nil
	}
	sidePath := strings.TrimSuffix(dest, ".jsonl")
	tmpSide := staged.plan(sidePath)
	target, err := fsbound.CreateDirEntry(destFd, tmpSide, 0o700)
	if err != nil {
		return copyErr(err)
	}
	defer target.Close()
	sideID, err := fileIdentity(target)
	if err != nil {
		return copyErr(err)
	}
	staged.SideIdentity = &sideID
	staged.Created = append(staged.Created, sidePath)
	if err = staged.record("staging"); err != nil {
		return err
	}
	root, dirs, err := transcriptParts(side)
	if err != nil {
		return copyErr(err)
	}
	source, err := fsbound.OpenBoundDir(root, append(dirs, sessionID), nil)
	if err != nil {
		return copyErr(err)
	}
	defer source.Close()
	if err = transcriptstage.CopyBoundDir(source, target); err != nil {
		return copyErr(err)
	}
	if err = publish(destFd, tmpSide, sessionID, sideID, true); err != nil {
		return copyErr(err)
	}
	return nil
}

func publish(parent *os.File, tmp, name string, id FileIdentity, dir bool) error {
	if got, err := identityAt(parent, tmp, dir); err != nil || got != id {
		return errors.New("temporary entry changed")
	}
	if err := fsbound.RenameExclusiveIn(parent, tmp, name); err != nil {
		return err
	}
	if got, err := identityAt(parent, name, dir); err != nil || got != id {
		return errors.New("published entry changed")
	}
	return nil
}

func (st *Staged) Finalize(sessionID string) error {
	src, dest, sourceIdentity, stagedIdentity := st.Source, st.Dest, st.SourceIdentity, st.DestIdentity
	if !transcriptstage.IsClaudeTranscript(src) || strings.TrimSuffix(filepath.Base(src), ".jsonl") != sessionID {
		return refuse("transcript_copy_failed", map[string]any{"message": "最終來源不是預期 session 的一般 transcript"})
	}
	source, err := localfs.OpenRegularFile(src)
	if err != nil {
		return copyErr(err)
	}
	defer source.Close()
	before, err := fileVersion(source)
	if err != nil {
		return copyErr(err)
	}
	if sourceIdentity != nil && *sourceIdentity != before.Identity {
		return refuse("transcript_copy_failed", map[string]any{"message": "來源 transcript 身份在 staging 後改變"})
	}
	config, parts, err := transcriptParts(dest)
	if err != nil {
		return refuse("transcript_copy_failed", map[string]any{"message": err.Error()})
	}
	destFd, err := fsbound.OpenBoundDir(config, parts, nil)
	if err != nil {
		return copyErr(err)
	}
	defer destFd.Close()
	destName := filepath.Base(dest)
	existing, err := fsbound.OpenEntry(destFd, destName)
	if err != nil {
		return copyErr(err)
	}
	defer existing.Close()
	current, err := fileIdentity(existing)
	if err != nil {
		return copyErr(err)
	}
	if st.Next != nil && current == *st.Next {
		st.DestIdentity, st.Next = st.Next, nil
		stagedIdentity = st.DestIdentity
		if err = st.record("ready"); err != nil {
			return err
		}
	}
	if stagedIdentity != nil && current != *stagedIdentity {
		return copyErr(errors.New("staged transcript replaced"))
	}
	equal := func(l, r *os.File) (bool, error) {
		ls, err := l.Stat()
		if err != nil {
			return false, err
		}
		rs, err := r.Stat()
		if err != nil {
			return false, err
		}
		if ls.Size() != rs.Size() {
			return false, nil
		}
		a, err := transcriptstage.IsPrefixOf(l, r)
		if err != nil || !a {
			return false, err
		}
		return transcriptstage.IsPrefixOf(r, l)
	}
	same, err := equal(source, existing)
	if err != nil {
		return copyErr(err)
	}
	if same {
		if err := ValidateCompleteTranscript(source); err != nil {
			return copyErr(err)
		}
		v, err := fileVersion(source)
		if err != nil {
			return copyErr(err)
		}
		if v != before {
			return refuse("transcript_copy_failed", map[string]any{"message": "來源 transcript 在最終驗證期間仍有變動"})
		}
		return nil
	}
	if stagedIdentity == nil {
		return refuse("transcript_copy_failed", map[string]any{"message": "目的 transcript 不屬於這次 promote，且尚未包含最後來源"})
	}
	original, err := fileVersion(existing)
	if err != nil {
		return copyErr(err)
	}
	ok, err := transcriptstage.IsPrefixOf(existing, source)
	if err != nil {
		return copyErr(err)
	}
	if !ok {
		return refuse("transcript_copy_failed", map[string]any{"message": "staged transcript 與來源內容分岔，拒絕覆寫"})
	}
	tmp := destName + ".preserved-" + db.NewULID()
	err = func() error {
		out, err := fsbound.CreateNewFileIn(destFd, tmp, 0o600)
		if err != nil {
			return err
		}
		defer out.Close()
		si, err := fileIdentity(out)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.NewSectionReader(source, 0, 1<<62)); err != nil {
			return err
		}
		if err := out.Sync(); err != nil {
			return err
		}

		staged, err := fsbound.OpenEntry(destFd, tmp)
		if err != nil {
			return err
		}
		defer staged.Close()
		if err := ValidateCompleteTranscript(staged); err != nil {
			return err
		}
		if v, err := fileVersion(source); err != nil {
			return err
		} else if v != before {
			return errors.New("source transcript changed during final copy")
		}
		now, err := localfs.OpenRegularFile(src)
		if err != nil {
			return err
		}
		v, err := fileVersion(now)
		now.Close()
		if err != nil {
			return err
		}
		if v != before {
			return errors.New("source transcript path changed during final copy")
		}
		st.Next = &si
		if err = st.record("ready"); err != nil {
			return err
		}
		if id, e := identityAt(destFd, tmp, false); e != nil || id != si {
			return errors.New("final temporary file replaced")
		}
		if id, e := identityAt(destFd, destName, false); e != nil || id != *stagedIdentity {
			return errors.New("staged transcript replaced")
		}
		if v, e := fileVersion(existing); e != nil || v != original {
			return errors.New("staged transcript changed before final sync")
		}
		if v, e := fileVersion(source); e != nil || v != before {
			return errors.New("source changed before final sync")
		}
		if err = fsbound.RenameIn(destFd, tmp, destName); err != nil {
			return err
		}
		if id, e := identityAt(destFd, destName, false); e != nil || id != si {
			return errors.New("final transcript publication could not be verified")
		}
		st.DestIdentity, st.Next = &si, nil
		return st.record("ready")
	}()
	if err != nil {
		return copyErr(err)
	}
	return nil
}

const sessionFileLimit = 1024 * 1024

func readSessionFile(path string) ([]byte, error) {
	f, err := localfs.OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, sessionFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > sessionFileLimit {
		return nil, errors.New("session file too large")
	}
	if !utf8.Valid(b) {
		return nil, errors.New("session file is not UTF-8")
	}
	return b, nil
}

func LocateFromConfigDir(dir string, pid int64) (Located, bool) {
	raw, err := readSessionFile(filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", pid)))
	if err != nil {
		return Located{}, false
	}
	sid, cwd, ok := ParseSessionFile(raw, pid)
	if !ok {
		return Located{}, false
	}
	src := filepath.Join(dir, "projects", CwdKey(cwd), sid+".jsonl")
	if st, err := os.Stat(src); err != nil || !st.Mode().IsRegular() {
		return Located{}, false
	}
	return Located{SessionID: sid, Src: src}, true
}
