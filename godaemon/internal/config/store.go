package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrConfigChangedOnDisk = ports.NewPortError(ports.PortConflict, "config.toml changed on disk; keeping the file as it is")

var ErrLivePath = ports.NewPortError(ports.PortInvalidInput, "shadow config store refuses the live ~/.config/agents-manager/config.toml")

var ErrUnportedRewrite = ports.NewPortError(ports.PortUnavailable, "config write needs a whole-file rewrite that Go does not port yet; refusing to write")

type Store struct {
	link string
	path string
	fs   ports.LocalFS

	mu   sync.Mutex
	cfg  Config
	base []byte

	beforeCommit func()
	hooks        Hooks
}

func OpenShadowStore(ctx context.Context, path string, lfs ports.LocalFS) (*Store, error) {
	if lfs == nil {
		return nil, ports.NewPortError(ports.PortInvalidInput, "config store requires non-nil LocalFS")
	}
	target, err := shadowTarget(path)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, &ports.PortError{Kind: ports.PortUnavailable, Message: "open config store canceled", Cause: err}
	}
	s := &Store{link: path, path: target, fs: lfs, cfg: DefaultConfig(), hooks: noHooks{}}
	base, err := s.readDisk(ctx)
	if err != nil {
		return nil, err
	}
	if base == nil {
		if base, err = s.createDefault(ctx); err != nil {
			return nil, err
		}
	}
	cfg, err := parseFile(base)
	if err != nil {
		return nil, err
	}
	s.cfg, s.base = cfg, base
	return s, nil
}

func (s *Store) createDefault(ctx context.Context) ([]byte, error) {
	text, err := renderOwned([]byte{}, DefaultConfig())
	if err != nil {
		return nil, err
	}
	if err := s.fs.WriteFileAtomic(ctx, s.path, text, 0o600); err != nil {
		return nil, fmt.Errorf("create %s: %w", s.path, err)
	}
	return s.readDisk(ctx)
}

func shadowTarget(path string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", ports.NewPortErrorCause(ports.PortUnavailable, "resolve home for live config guard", err)
	}
	live := filepath.Join(home, ".config", "agents-manager", fileName)
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", ports.NewPortErrorCause(ports.PortInvalidInput, "config store path is not absolute", err)
	}
	target := resolvePath(abs)
	if sameLocation(target, resolvePath(live)) {
		return "", ErrLivePath
	}
	return target, nil
}

func sameLocation(a, b string) bool {
	ra, rb := resolvePath(a), resolvePath(b)
	if strings.EqualFold(ra, rb) {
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

func (s *Store) Get() (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fresh()
}

func (s *Store) fresh() (Config, error) {
	if s.base == nil {
		return DefaultConfig(), nil
	}
	return Parse(s.base)
}

func (s *Store) Update(ctx context.Context, edit func(*Config) error) error {
	_, err := s.Change(ctx, edit)
	return err
}

func (s *Store) Change(ctx context.Context, edit func(*Config) error) (Change, error) {
	return s.ChangeGuarded(ctx, edit, nil)
}

func (s *Store) ChangeGuarded(ctx context.Context, edit func(*Config) error, guard func(Config) error) (Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Change{}, &ports.PortError{Kind: ports.PortUnavailable, Message: "config update canceled", Cause: err}
	}
	target, err := shadowTarget(s.link)
	if err != nil {
		return Change{}, err
	}
	s.path = target
	disk, err := s.readDisk(ctx)
	if err != nil {
		return Change{}, err
	}
	if !bytes.Equal(disk, s.base) {
		old := s.cfg
		if err := s.reloadLocked(disk); err != nil {
			return Change{}, err
		}
		if !Equal(old, s.cfg) {
			s.hooks.AuditExternalChange(ctx, s.path, old, s.cfg)
		}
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
	text, err := renderOwned(s.base, next)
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

func (s *Store) reloadLocked(disk []byte) error {
	if disk == nil {
		s.cfg, s.base = DefaultConfig(), nil
		return nil
	}
	if len(bytes.TrimSpace(disk)) == 0 {
		return fmt.Errorf("config.toml changed on disk but is blank; keeping the in-memory config")
	}
	cfg, err := parseFile(disk)
	if err != nil {
		return fmt.Errorf("config.toml changed on disk and could not be re-read: %w", err)
	}
	s.cfg, s.base = cfg, disk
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
	if !bytes.Equal(disk, s.base) {
		return ErrConfigChangedOnDisk
	}
	if err := s.fs.WriteFileAtomic(ctx, s.path, text, mode); err != nil {
		return fmt.Errorf("write %s: %w", s.path, err)
	}
	s.cfg, s.base = next, text
	return nil
}

func (s *Store) readDisk(ctx context.Context) ([]byte, error) {
	if _, err := s.fs.Stat(ctx, s.path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, lstatErr := s.fs.Lstat(ctx, s.path); lstatErr == nil {
				return nil, fmt.Errorf("%s is an unresolvable symlink", s.path)
			}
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
