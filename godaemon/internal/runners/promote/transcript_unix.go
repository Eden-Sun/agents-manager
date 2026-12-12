//go:build unix

package promote

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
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
	"golang.org/x/sys/unix"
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

type Staged struct {
	Created        []string
	Dest           string
	Source         string
	SourceIdentity *FileIdentity
	DestIdentity   *FileIdentity
}

func (s *Staged) sourceFor(path string) string {
	if s.Source == "" {
		return ""
	}
	if path == s.Dest {
		return s.Source
	}
	return filepath.Join(filepath.Dir(s.Source), strings.TrimSuffix(filepath.Base(s.Source), ".jsonl"))
}

func isPrefixFile(destPath, srcPath string) bool {
	d, err := localfs.OpenRegularFile(destPath)
	if err != nil {
		return false
	}
	defer d.Close()
	s, err := localfs.OpenRegularFile(srcPath)
	if err != nil {
		return false
	}
	defer s.Close()
	bufD := make([]byte, 32*1024)
	bufS := make([]byte, 32*1024)
	for {
		nd, errD := io.ReadFull(d, bufD)
		if nd > 0 {
			ns, _ := io.ReadFull(s, bufS[:nd])
			if ns < nd || !bytes.Equal(bufD[:nd], bufS[:ns]) {
				return false
			}
		}
		if errD == io.EOF || errD == io.ErrUnexpectedEOF {
			return true
		}
		if errD != nil {
			return false
		}
	}
}

func isPrefixTree(destDir, srcDir string) bool {
	ok := true
	err := filepath.WalkDir(destDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			ok = false
			return nil
		}
		rel, rerr := filepath.Rel(destDir, path)
		if rerr != nil || !isPrefixFile(path, filepath.Join(srcDir, rel)) {
			ok = false
		}
		return nil
	})
	return err == nil && ok
}

func stillPrefixOfSource(dest, source string) bool {
	if source == "" {
		return false
	}
	st, err := os.Lstat(dest)
	if err != nil {
		return false
	}
	if st.IsDir() {
		return isPrefixTree(dest, source)
	}
	if !st.Mode().IsRegular() {
		return false
	}
	return isPrefixFile(dest, source)
}

func chmodPrivateFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Chmod(0o600)
}

func chmodPrivateTree(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		if st.Mode().IsRegular() {
			return chmodPrivateFile(path)
		}
		return nil
	}
	return filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			return chmodPrivateFile(p)
		}
		return nil
	})
}

func preserveCreated(path string) {
	if err := chmodPrivateTree(path); err != nil {
		slog.Warn("promote rollback could not tighten a preserved copy permissions", "path", path, "error", err)
	}
	config, parts, err := transcriptParts(path)
	if err != nil {
		slog.Warn("promote rollback kept a staged copy in place; cannot parse its directory", "path", path, "error", err)
		return
	}
	parent, err := fsbound.OpenBoundDir(config, parts, nil)
	if err != nil {
		slog.Warn("promote rollback kept a staged copy in place; cannot open its directory", "path", path, "error", err)
		return
	}
	defer parent.Close()
	base := filepath.Base(path)
	newBase := base + ".preserved-" + db.NewULID()
	if err := fsbound.RenameNoreplaceIn(parent, base, newBase); err != nil {
		slog.Warn("promote rollback could not preserve a staged copy", "path", path, "error", err)
		return
	}
	slog.Warn("promote rollback preserved a staged copy that is no longer a prefix of its source", "path", path, "preserved_as", filepath.Join(filepath.Dir(path), newBase))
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

func (s *Staged) Undo() {
	config, parts, err := transcriptParts(s.Dest)
	if err != nil {
		return
	}
	parent, err := fsbound.OpenBoundDir(config, parts, nil)
	if err != nil {
		return
	}
	defer parent.Close()
	for i := len(s.Created) - 1; i >= 0; i-- {
		path := s.Created[i]
		if !stillPrefixOfSource(path, s.sourceFor(path)) {
			preserveCreated(path)
			continue
		}
		_ = fsbound.RemoveTreeIn(parent, filepath.Base(path))
	}
}

func StageTranscript(src, destDir, sessionID string, tmpID func() string) (*Staged, error) {
	dest := filepath.Join(destDir, sessionID+".jsonl")
	staged := &Staged{Dest: dest, Source: src}
	if !transcriptstage.IsClaudeTranscript(src) {
		return nil, refuse("transcript_copy_failed", map[string]any{"message": "來源不是 projects/<cwd>/<id>.jsonl 的一般檔"})
	}
	config, parts, err := transcriptParts(dest)
	if err != nil {
		return nil, refuse("transcript_copy_failed", map[string]any{"message": err.Error()})
	}
	destFd, err := fsbound.CreatePrivateBoundDirs(config, parts)
	if err != nil {
		return nil, copyErr(err)
	}
	defer destFd.Close()
	from, err := localfs.OpenRegularFile(src)
	if err != nil {
		return nil, copyErr(err)
	}
	defer from.Close()
	sid, err := fileIdentity(from)
	if err != nil {
		return nil, copyErr(err)
	}
	staged.SourceIdentity = &sid
	destName := filepath.Base(dest)
	existing, err := fsbound.OpenEntry(destFd, destName)
	switch {
	case err == nil:
		defer existing.Close()
		sm, err := from.Stat()
		if err != nil {
			return nil, copyErr(err)
		}
		dm, err := existing.Stat()
		if err != nil {
			return nil, copyErr(err)
		}
		did, err := fileIdentity(existing)
		if err != nil {
			return nil, copyErr(err)
		}
		if did == sid {
			return staged, nil
		}
		if sm.Size() == dm.Size() {
			ok, err := transcriptstage.IsPrefixOf(from, existing)
			if err != nil {
				return nil, copyErr(err)
			}
			if ok {
				return staged, nil
			}
		}
		return nil, refuse("transcript_exists", map[string]any{"path": dest})
	case !fsbound.IsNotExist(err):
		return nil, copyErr(err)
	}
	tmp := ".promote-" + tmpID() + ".tmp"
	copied := func() error {
		to, err := fsbound.CreateNewFileIn(destFd, tmp, 0o600)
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
		if err := fsbound.LinkIn(destFd, tmp, destName); err != nil {
			return err
		}
		return fsbound.UnlinkIn(destFd, tmp)
	}()
	if copied != nil {
		_ = fsbound.UnlinkIn(destFd, tmp)
		if errors.Is(copied, unix.EEXIST) {
			return nil, refuse("transcript_exists", map[string]any{"path": dest})
		}
		return nil, copyErr(copied)
	}
	staged.Created = append(staged.Created, dest)
	d, err := fsbound.OpenEntry(destFd, destName)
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
	sourceIsDir := false
	if st, err := os.Lstat(cs); err == nil && st.IsDir() {
		sourceIsDir = true
	}
	destExists := false
	if f, err := fsbound.OpenDirEntry(destFd, stem); err == nil {
		f.Close()
		destExists = true
	} else if f, err := fsbound.OpenEntry(destFd, stem); err == nil {
		f.Close()
		destExists = true
	}
	if sourceIsDir && !destExists {
		cd := filepath.Join(destDir, stem)
		if err := transcriptstage.CopyDirPrivate(cs, cd); err == nil {
			staged.Created = append(staged.Created, cd)
		} else {
			_ = fsbound.RemoveTreeIn(destFd, stem)
		}
	}
	return staged, nil
}

func FinalizeStagedTranscript(src, dest, sessionID string, sourceIdentity, stagedIdentity *FileIdentity, tmpID func() string) error {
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
	if current != *stagedIdentity {
		return refuse("transcript_copy_failed", map[string]any{"message": "staged transcript 身份在 promote 後改變"})
	}
	ok, err := transcriptstage.IsPrefixOf(existing, source)
	if err != nil {
		return copyErr(err)
	}
	if !ok {
		return refuse("transcript_copy_failed", map[string]any{"message": "staged transcript 與來源內容分岔，拒絕覆寫"})
	}
	tmp := ".promote-final-" + tmpID() + ".tmp"
	err = func() error {
		out, err := fsbound.CreateNewFileIn(destFd, tmp, 0o600)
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
		cur, err := fsbound.OpenEntry(destFd, destName)
		if err != nil {
			return err
		}
		ci, err := fileIdentity(cur)
		cur.Close()
		if err != nil {
			return err
		}
		if ci != *stagedIdentity {
			return errors.New("staged transcript identity changed before publish")
		}
		if err := fsbound.RenameIn(destFd, tmp, destName); err != nil {
			return err
		}
		pub, err := fsbound.OpenEntry(destFd, destName)
		if err != nil {
			return err
		}
		pi, err := fileIdentity(pub)
		pub.Close()
		if err != nil {
			return err
		}
		si, err := fileIdentity(staged)
		if err != nil {
			return err
		}
		if pi != si {
			return errors.New("final transcript publication could not be verified")
		}
		return nil
	}()
	if err != nil {
		_ = fsbound.UnlinkIn(destFd, tmp)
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
