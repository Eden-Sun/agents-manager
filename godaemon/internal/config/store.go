package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appdir"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrConfigChangedOnDisk = ports.NewPortError(ports.PortConflict, "config.toml changed on disk; keeping the file as it is")

var ErrLivePath = ports.NewPortError(ports.PortInvalidInput, "shadow config store refuses the live config.toml")

var ErrUnportedRewrite = ports.NewPortError(ports.PortUnavailable, "config.toml cannot be written by Go without losing or misplacing data; keeping the file as it is")

type Store struct {
	live bool
	link string
	path string
	fs   ports.LocalFS

	gate chan struct{}
	cfg  Config
	base []byte
	seen []byte
	hot  []byte
	disk hotFile
	memo *freshMemo

	beforeCommit func()
	hooks        Hooks
}

func OpenShadowStore(ctx context.Context, path string, lfs ports.LocalFS) (*Store, error) {
	return openStore(ctx, path, lfs, false)
}

func OpenLiveStore(ctx context.Context, path string, lfs ports.LocalFS) (*Store, error) {
	if lfs == nil || lfs.PortMode() != ports.ModeLive || !filepath.IsAbs(path) {
		return nil, ports.NewPortError(ports.PortInvalidInput, "live store requires live filesystem and absolute path")
	}
	return openStore(ctx, path, lfs, true)
}

func (s *Store) target() (string, error) {
	if s.live {
		return resolvePath(s.link), nil
	}
	return shadowTarget(s.link)
}

func openStore(ctx context.Context, path string, lfs ports.LocalFS, live bool) (*Store, error) {
	if lfs == nil {
		return nil, ports.NewPortError(ports.PortInvalidInput, "config store requires non-nil LocalFS")
	}
	s := &Store{link: path, live: live, fs: lfs, gate: make(chan struct{}, 1), cfg: DefaultConfig(), hooks: noHooks{}}
	target, err := s.target()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, &ports.PortError{Kind: ports.PortUnavailable, Message: "open config store canceled", Cause: err}
	}
	s.path = target
	base, err := s.readDisk(ctx)
	if err != nil {
		return nil, err
	}
	if base == nil {
		if live {
			return nil, fmt.Errorf("live config: %w", fs.ErrNotExist)
		}
		if base, err = s.createDefault(ctx); err != nil {
			return nil, err
		}
	}
	cfg, err := parseFile(s.path, base)
	if err != nil {
		return nil, err
	}
	s.cfg, s.base, s.seen = cfg, base, base
	s.settleLocked(base)
	return s, nil
}

func CreateDefaultIfMissing(ctx context.Context, path string, lfs ports.LocalFS) error {
	cfg := DefaultConfig()
	external := false
	cfg.Server.ExternalAccess = &external
	text, err := rewrite(cfg, nil)
	if err != nil {
		return err
	}
	_ = lfs.MkdirAll(ctx, filepath.Dir(path), 0o777)
	unlock, err := lfs.LockExclusive(ctx, path+".lock")
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer func() { _ = unlock.Close() }()
	if _, err := lfs.Stat(ctx, path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return lfs.WriteFileAtomic(ctx, path, text, 0o600)
}

func (s *Store) createDefault(ctx context.Context) ([]byte, error) {
	text, err := rewrite(DefaultConfig(), nil)
	if err != nil {
		return nil, err
	}
	_ = s.fs.MkdirAll(ctx, filepath.Dir(s.path), 0o777)
	unlock, err := s.fs.LockExclusive(ctx, s.path+".lock")
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", s.path, err)
	}
	defer func() { _ = unlock.Close() }()
	if disk, err := s.readDisk(ctx); err != nil || disk != nil {
		return disk, err
	}
	if err := s.fs.WriteFileAtomic(ctx, s.path, text, 0o600); err != nil {
		return nil, fmt.Errorf("create %s: %w", s.path, err)
	}
	disk, err := s.readDisk(ctx)
	if err == nil && disk == nil {
		err = fmt.Errorf("read %s after creating it: %w", s.path, fs.ErrNotExist)
	}
	return disk, err
}

func sameDisk(a, b []byte) bool {
	return (a == nil) == (b == nil) && bytes.Equal(a, b)
}

func shadowTarget(path string) (string, error) {
	dir, err := appdir.Dir()
	if err != nil {
		return "", ports.NewPortErrorCause(ports.PortUnavailable, "resolve home for live config guard", err)
	}
	live := filepath.Join(dir, fileName)
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", ports.NewPortErrorCause(ports.PortInvalidInput, "config store path is not absolute", err)
	}
	target := resolvePath(abs)
	if sameLocation(target, live) {
		return "", ErrLivePath
	}
	if dataDir := os.Getenv("AM_DATA_DIR"); dataDir != "" && sameLocation(target, filepath.Join(dataDir, fileName)) {
		return "", ErrLivePath
	}
	return target, nil
}

func sameLocation(a, b string) bool {
	ra, rb := canonicalForCompare(resolvePath(a)), canonicalForCompare(resolvePath(b))
	if strings.EqualFold(ra, rb) {
		return true
	}
	fa, aErr := os.Stat(ra)
	fb, bErr := os.Stat(rb)
	if aErr == nil && bErr == nil && os.SameFile(fa, fb) {
		return true
	}
	da, errA := os.Stat(filepath.Dir(a))
	db, errB := os.Stat(filepath.Dir(b))
	return errA == nil && errB == nil && os.SameFile(da, db) && strings.EqualFold(filepath.Base(a), filepath.Base(b))
}

func resolvePath(p string) string {
	rest := ""
	cur := filepath.Clean(p)
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Join(cur, rest)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func (s *Store) Path() string { return s.path }

func (s *Store) lock() { s.gate <- struct{}{} }

func (s *Store) unlock() { <-s.gate }

func (s *Store) lockCtx(ctx context.Context, what string) error {
	select {
	case s.gate <- struct{}{}:
		return nil
	default:
	}
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return &ports.PortError{Kind: ports.PortUnavailable, Message: what + " canceled while waiting for another config.toml write", Cause: ctx.Err()}
	}
}

func (s *Store) Get() (Config, error) {
	s.lock()
	defer s.unlock()
	return s.fresh()
}

type freshMemo struct {
	base, hot []byte
	cfg       Config
}

func (s *Store) fresh() (Config, error) {
	if s.base == nil {
		return s.cfg.clone(), nil
	}
	if m := s.memo; m != nil && bytes.Equal(m.base, s.base) && bytes.Equal(m.hot, s.hot) {
		return m.cfg.clone(), nil
	}
	cfg, err := Parse(s.base)
	if err != nil {
		return cfg, err
	}
	if s.hot != nil {
		hot, err := Parse(s.hot)
		if err != nil {
			return Config{}, err
		}
		copyHotSections(&cfg, hot)
	}
	s.memo = &freshMemo{base: bytes.Clone(s.base), hot: bytes.Clone(s.hot), cfg: cfg.clone()}
	return cfg, nil
}

func (s *Store) Update(ctx context.Context, edit func(*Config) error) error {
	_, err := s.Change(ctx, edit)
	return err
}

func (s *Store) Change(ctx context.Context, edit func(*Config) error) (Change, error) {
	return s.ChangeGuarded(ctx, edit, nil)
}

func (s *Store) ChangeGuarded(ctx context.Context, edit func(*Config) error, guard func(Config) error) (Change, error) {
	return s.changeGuarded(ctx, edit, guard, nil, false)
}

func (s *Store) ChangeGuardedIfWritten(ctx context.Context, expected []byte, edit func(*Config) error, guard func(Config) error) (Change, error) {
	if expected == nil {
		return Change{}, ErrConfigChangedOnDisk
	}
	return s.changeGuarded(ctx, edit, guard, expected, true)
}

func (s *Store) changeGuarded(ctx context.Context, edit func(*Config) error, guard func(Config) error, expected []byte, check bool) (Change, error) {
	if err := s.lockCtx(ctx, "config update"); err != nil {
		return Change{}, err
	}
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return Change{}, &ports.PortError{Kind: ports.PortUnavailable, Message: "config update canceled", Cause: err}
	}
	target, err := s.target()
	if err != nil {
		return Change{}, err
	}
	s.path = target
	disk, err := s.readDisk(ctx)
	if err != nil {
		return Change{}, err
	}
	if check && !sameDisk(disk, expected) {
		return Change{}, ErrConfigChangedOnDisk
	}
	if err := s.adoptDisk(ctx, disk); err != nil {
		return Change{}, err
	}
	before, err := s.fresh()
	if err != nil {
		return Change{}, err
	}
	next, err := s.fresh()
	if err != nil {
		return Change{}, err
	}
	if err := edit(&next); err != nil {
		return Change{}, err
	}
	canonicalProjects(&next)
	if err := s.hooks.ValidateProjection(next); err != nil {
		return Change{}, err
	}
	if guard != nil {
		if err := guard(next); err != nil {
			return Change{}, err
		}
	}
	if Equal(next, before) {
		return Change{Before: before, Next: next}, nil
	}
	if !Equal(unowned(next), unowned(before)) {
		return Change{}, fmt.Errorf("%w: edit changes a section Go does not own yet", ErrUnportedRewrite)
	}
	text, err := render(s.base, nil, s.seen, next)
	if err != nil {
		return Change{}, fmt.Errorf("render %s: %w", s.path, err)
	}
	base := s.base
	if err := s.commitLocked(ctx, text, next); err != nil {
		return Change{}, err
	}
	s.hooks.AuditWrite(ctx, s.path, before, next)
	return Change{Before: before, Next: next, Base: base, Written: text}, nil
}

func (s *Store) adoptDisk(ctx context.Context, disk []byte) error {
	if disk == nil {
		s.base, s.hot = nil, nil
		return nil
	}
	if len(bytes.TrimSpace(disk)) == 0 {
		return fmt.Errorf("config.toml changed on disk but is blank; keeping the in-memory config")
	}
	if sameDisk(disk, s.base) && s.hot == nil {
		s.disk.settle(disk)
		return nil
	}
	cfg, err := parseFile(s.path, disk)
	if err != nil {
		return fmt.Errorf("config.toml changed on disk and could not be re-read: %w", err)
	}
	old := s.cfg
	s.cfg, s.base, s.seen = cfg, disk, disk
	s.settleLocked(disk)
	if !Equal(old, cfg) {
		s.hooks.AuditExternalChange(ctx, s.path, old, cfg)
	}
	return nil
}

func (s *Store) commitLocked(ctx context.Context, text []byte, next Config) error {
	unlock, err := s.fs.LockExclusive(ctx, s.path+".lock")
	if err != nil {
		return fmt.Errorf("lock %s: %w", s.path, err)
	}
	defer func() { _ = unlock.Close() }()

	mode := fs.FileMode(0o600)
	if info, statErr := s.fs.Stat(ctx, s.path); statErr == nil {
		mode = info.Mode().Perm()
	}
	if s.beforeCommit != nil {
		s.beforeCommit()
	}
	disk, err := s.readDisk(ctx)
	if err != nil {
		return err
	}
	if !sameDisk(disk, s.base) {
		return ErrConfigChangedOnDisk
	}
	if err := s.fs.WriteFileAtomic(ctx, s.path, text, mode); err != nil {
		return fmt.Errorf("write %s: %w", s.path, err)
	}
	s.cfg, s.base, s.seen = next, text, text
	s.settleLocked(text)
	return nil
}

func unresolvableSymlink(ctx context.Context, lfs ports.LocalFS, path string) bool {
	info, err := lfs.Lstat(ctx, path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

func unresolvableSymlinkError(path string) error {
	return fmt.Errorf("%s 是解析不了的 symlink：拒絕用預設設定蓋掉它（先把連結的目標放回來）", path)
}

func (s *Store) readDisk(ctx context.Context) ([]byte, error) {
	if runtime.GOOS == "windows" && !s.live {
		if _, err := shadowTarget(s.path); err != nil {
			return nil, err
		}
	}
	if _, err := s.fs.Stat(ctx, s.path); err != nil {
		if unresolvableSymlink(ctx, s.fs, s.path) {
			return nil, unresolvableSymlinkError(s.link)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s: %w", s.path, err)
	}
	raw, err := s.fs.ReadFile(ctx, s.path, 0)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.path, err)
	}
	if raw == nil {
		raw = []byte{}
	}
	return raw, nil
}
