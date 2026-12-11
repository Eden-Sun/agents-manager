//go:build unix

package promote

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

func IsClaudeTranscript(src string) bool {
	if filepath.Ext(src) != ".jsonl" {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(src), "/") {
		if part == ".." {
			return false
		}
	}
	cwdDir := filepath.Dir(src)
	projectsDir := filepath.Dir(cwdDir)
	if filepath.Base(projectsDir) != "projects" {
		return false
	}
	realDir := func(p string) bool {
		st, err := os.Lstat(p)
		return err == nil && st.IsDir()
	}
	if !realDir(projectsDir) || !realDir(cwdDir) {
		return false
	}
	st, err := os.Lstat(src)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Nlink == 1
}

func IsPrefixOf(a, b *os.File) (bool, error) {
	ba, bb := make([]byte, 64*1024), make([]byte, 64*1024)
	var off int64
	for {
		n, err := a.ReadAt(ba, off)
		if n == 0 {
			if err == nil || errors.Is(err, io.EOF) {
				return true, nil
			}
			return false, err
		}
		got := 0
		for got < n {
			m, err := b.ReadAt(bb[got:n], off+int64(got))
			if m == 0 {
				if err == nil || errors.Is(err, io.EOF) {
					return false, nil
				}
				return false, err
			}
			got += m
		}
		if !bytes.Equal(ba[:n], bb[:n]) {
			return false, nil
		}
		off += int64(n)
	}
}

var errInvalidTranscript = errors.New("invalid transcript")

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
		if len(line) > 0 && !json.Valid(line) {
			return errors.New("incomplete JSONL record: " + errInvalidTranscript.Error())
		}
	}
}

func copyErr(e error) error {
	return refuse("transcript_copy_failed", map[string]any{"message": e.Error()})
}

type Staged struct {
	Created        []string
	Dest           string
	SourceIdentity *FileIdentity
	DestIdentity   *FileIdentity
}

func (s *Staged) Undo() {
	for i := len(s.Created) - 1; i >= 0; i-- {
		_ = os.RemoveAll(s.Created[i])
	}
}

func StageTranscript(src, destDir, sessionID string, tmpID func() string) (*Staged, error) {
	dest := filepath.Join(destDir, sessionID+".jsonl")
	staged := &Staged{Dest: dest}
	if !IsClaudeTranscript(src) {
		return nil, refuse("transcript_copy_failed", map[string]any{"message": "來源不是 projects/<cwd>/<id>.jsonl 的一般檔"})
	}
	if filepath.Base(filepath.Dir(destDir)) != "projects" {
		return nil, refuse("transcript_copy_failed", map[string]any{"message": "目的目錄不是 projects/<cwd>"})
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return nil, copyErr(err)
	}
	from, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, copyErr(err)
	}
	defer from.Close()
	sid, err := fileIdentity(from)
	if err != nil {
		return nil, copyErr(err)
	}
	staged.SourceIdentity = &sid
	if existing, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_NOFOLLOW, 0); err == nil {
		defer existing.Close()
		sm, _ := from.Stat()
		dm, _ := existing.Stat()
		did, _ := fileIdentity(existing)
		if did == sid {
			return staged, nil
		}
		if sm.Size() == dm.Size() {
			if ok, err := IsPrefixOf(from, existing); err != nil {
				return nil, copyErr(err)
			} else if ok {
				return staged, nil
			}
		}
		return nil, refuse("transcript_exists", map[string]any{"path": dest})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, copyErr(err)
	}
	tmp := filepath.Join(destDir, ".promote-"+tmpID()+".tmp")
	copied := func() error {
		to, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		defer to.Close()
		if _, err := io.Copy(to, io.NewSectionReader(from, 0, 1<<62)); err != nil {
			return err
		}
		if err := to.Sync(); err != nil {
			return err
		}
		if err := os.Link(tmp, dest); err != nil {
			return err
		}
		return os.Remove(tmp)
	}()
	if copied != nil {
		_ = os.Remove(tmp)
		if errors.Is(copied, os.ErrExist) {
			return nil, refuse("transcript_exists", map[string]any{"path": dest})
		}
		return nil, copyErr(copied)
	}
	staged.Created = append(staged.Created, dest)
	d, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, copyErr(err)
	}
	did, err := fileIdentity(d)
	d.Close()
	if err != nil {
		return nil, copyErr(err)
	}
	staged.DestIdentity = &did
	stem := strings.TrimSuffix(filepath.Base(src), ".jsonl")
	cs := filepath.Join(filepath.Dir(src), stem)
	cd := filepath.Join(destDir, stem)
	if st, err := os.Lstat(cs); err == nil && st.IsDir() {
		if _, err := os.Lstat(cd); errors.Is(err, os.ErrNotExist) {
			if copyDirPrivate(cs, cd) == nil {
				staged.Created = append(staged.Created, cd)
			} else {
				_ = os.RemoveAll(cd)
			}
		}
	}
	return staged, nil
}

func copyDirPrivate(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.Mkdir(target, 0o700)
		case d.Type().IsRegular():
			in, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
			if err != nil {
				return err
			}
			defer out.Close()
			_, err = io.Copy(out, in)
			return err
		}
		return nil
	})
}

func FinalizeStagedTranscript(src, dest, sessionID string, sourceIdentity, stagedIdentity *FileIdentity, tmpID func() string) error {
	if !IsClaudeTranscript(src) || strings.TrimSuffix(filepath.Base(src), ".jsonl") != sessionID {
		return refuse("transcript_copy_failed", map[string]any{"message": "最終來源不是預期 session 的一般 transcript"})
	}
	source, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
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
	destDir := filepath.Dir(dest)
	if filepath.Base(filepath.Dir(destDir)) != "projects" {
		return refuse("transcript_copy_failed", map[string]any{"message": "目的目錄不是 projects/<cwd>"})
	}
	existing, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return copyErr(err)
	}
	defer existing.Close()
	current, err := fileIdentity(existing)
	if err != nil {
		return copyErr(err)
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
		a, err := IsPrefixOf(l, r)
		if err != nil || !a {
			return false, err
		}
		return IsPrefixOf(r, l)
	}
	same, err := equal(source, existing)
	if err != nil {
		return copyErr(err)
	}
	if same {
		if err := ValidateCompleteTranscript(source); err != nil {
			return copyErr(err)
		}
		if v, err := fileVersion(source); err != nil || v != before {
			return refuse("transcript_copy_failed", map[string]any{"message": "來源 transcript 在最終驗證期間仍有變動"})
		}
		return nil
	}
	if stagedIdentity == nil {
		return refuse("transcript_copy_failed", map[string]any{"message": "目的 transcript 不屬於這次 promote，且尚未包含最後來源"})
	}
	if current != *stagedIdentity {
		return refuse("transcript_copy_failed", map[string]any{"message": "staged transcript 身份在 promote 後改變"})
	}
	if ok, err := IsPrefixOf(existing, source); err != nil {
		return copyErr(err)
	} else if !ok {
		return refuse("transcript_copy_failed", map[string]any{"message": "staged transcript 與來源內容分岔，拒絕覆寫"})
	}
	tmp := filepath.Join(destDir, ".promote-final-"+tmpID()+".tmp")
	err = func() error {
		out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.NewSectionReader(source, 0, 1<<62)); err != nil {
			out.Close()
			return err
		}
		if err := out.Sync(); err != nil {
			out.Close()
			return err
		}
		out.Close()
		staged, err := os.OpenFile(tmp, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer staged.Close()
		if err := ValidateCompleteTranscript(staged); err != nil {
			return err
		}
		if v, err := fileVersion(source); err != nil || v != before {
			return errors.New("source transcript changed during final copy")
		}
		now, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		v, err := fileVersion(now)
		now.Close()
		if err != nil || v != before {
			return errors.New("source transcript path changed during final copy")
		}
		cur, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		ci, err := fileIdentity(cur)
		cur.Close()
		if err != nil || ci != *stagedIdentity {
			return errors.New("staged transcript identity changed before publish")
		}
		if err := os.Rename(tmp, dest); err != nil {
			return err
		}
		pub, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		pi, err := fileIdentity(pub)
		pub.Close()
		si, err2 := fileIdentity(staged)
		if err != nil || err2 != nil || pi != si {
			return errors.New("final transcript publication could not be verified")
		}
		return nil
	}()
	if err != nil {
		_ = os.Remove(tmp)
		return copyErr(err)
	}
	return nil
}
