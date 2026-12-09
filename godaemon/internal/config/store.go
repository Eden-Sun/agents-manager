package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrConfigChangedOnDisk = ports.NewPortError(ports.PortConflict, "config.toml changed on disk; keeping the file as it is")

var ErrLivePath = ports.NewPortError(ports.PortInvalidInput, "shadow config store refuses the live ~/.config/agents-manager/config.toml")

type Renderer func(base []byte, next Config) ([]byte, error)

type Store struct {
	path   string
	fs     ports.LocalFS
	render Renderer

	mu   sync.Mutex
	cfg  Config
	base []byte

	beforeCommit func()
}

func OpenShadowStore(ctx context.Context, path string, lfs ports.LocalFS, render Renderer) (*Store, error) {
	if lfs == nil {
		return nil, ports.NewPortError(ports.PortInvalidInput, "config store requires non-nil LocalFS")
	}
	if render == nil {
		return nil, ports.NewPortError(ports.PortInvalidInput, "config store requires a renderer")
	}
	if err := refuseLivePath(path); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, &ports.PortError{Kind: ports.PortUnavailable, Message: "open config store canceled", Cause: err}
	}
	s := &Store{path: path, fs: lfs, render: render, cfg: DefaultConfig()}
	base, err := s.readDisk(ctx)
	if err != nil {
		return nil, err
	}
	if base != nil {
		cfg, err := Parse(base)
		if err != nil {
			return nil, err
		}
		s.cfg, s.base = cfg, base
	}
	return s, nil
}

func refuseLivePath(path string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return ports.NewPortErrorCause(ports.PortUnavailable, "resolve home for live config guard", err)
	}
	live := filepath.Join(home, ".config", "agents-manager", fileName)
	abs, err := filepath.Abs(path)
	if err != nil {
		return ports.NewPortErrorCause(ports.PortInvalidInput, "config store path is not absolute", err)
	}
	if filepath.Clean(abs) == filepath.Clean(live) {
		return ErrLivePath
	}
	return nil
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return &ports.PortError{Kind: ports.PortUnavailable, Message: "config update canceled", Cause: err}
	}
	disk, err := s.readDisk(ctx)
	if err != nil {
		return err
	}
	if !bytes.Equal(disk, s.base) {
		if err := s.reloadLocked(disk); err != nil {
			return err
		}
	}
	before, err := s.fresh()
	if err != nil {
		return err
	}
	next, err := s.fresh()
	if err != nil {
		return err
	}
	if err := edit(&next); err != nil {
		return err
	}
	if reflect.DeepEqual(next, before) {
		return nil
	}
	text, err := s.render(s.base, next)
	if err != nil {
		return fmt.Errorf("render %s: %w", s.path, err)
	}
	return s.commitLocked(ctx, text, next)
}

func (s *Store) reloadLocked(disk []byte) error {
	if disk == nil {
		s.cfg, s.base = DefaultConfig(), nil
		return nil
	}
	if len(bytes.TrimSpace(disk)) == 0 {
		return fmt.Errorf("config.toml changed on disk but is blank; keeping the in-memory config")
	}
	cfg, err := Parse(disk)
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
