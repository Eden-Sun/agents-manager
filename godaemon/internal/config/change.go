package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/BurntSushi/toml"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrChangedAfterCreate = ports.NewPortError(ports.PortConflict, "config.toml changed after this change created it; keeping the file as it is")

var errChangedDuringRestore = errors.New("config.toml changed during the restore write")

type Change struct {
	Before, Next Config
	Base         []byte
	Written      []byte
}

func RebuildChange(base, written []byte) (Change, error) {
	if written == nil {
		return Change{}, nil
	}
	before := DefaultConfig()
	if base != nil {
		var err error
		if before, err = Parse(base); err != nil {
			return Change{}, err
		}
	}
	next, err := Parse(written)
	if err != nil {
		return Change{}, err
	}
	return Change{Before: before, Next: next, Base: base, Written: written}, nil
}

func (s *Store) Undo(ctx context.Context, c Change) error {
	if err := s.lockCtx(ctx, "config undo"); err != nil {
		return err
	}
	defer s.unlock()
	if c.Written == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return &ports.PortError{Kind: ports.PortUnavailable, Message: "config undo canceled", Cause: err}
	}
	target, err := s.target()
	if err != nil {
		return err
	}
	s.path = target
	disk, err := s.readDisk(ctx)
	if err != nil {
		return err
	}
	if sameDisk(disk, c.Written) {
		restored, err := s.restoreIfExpected(ctx, c.Written, c.Base)
		if err != nil {
			return err
		}
		if restored {
			s.cfg, s.base = c.Before, c.Base
			s.settleLocked(c.Base)
			if c.Base != nil {
				s.seen = c.Base
			}
			s.hooks.AuditWrite(ctx, s.path, c.Next, c.Before)
			return nil
		}
		if disk, err = s.readDisk(ctx); err != nil {
			return err
		}
	}
	if c.Base == nil {
		return ErrChangedAfterCreate
	}
	if err := s.adoptDisk(ctx, disk); err != nil {
		return err
	}
	reloaded := s.cfg
	latest, err := configTree(s.cfg)
	if err != nil {
		return err
	}
	before, err := configTree(c.Before)
	if err != nil {
		return err
	}
	applied, err := configTree(c.Next)
	if err != nil {
		return err
	}
	merged := cloneTree(latest)
	if err := undoTable(merged, before, applied, ""); err != nil {
		return err
	}
	next, err := configFromTree(merged)
	if err != nil {
		return fmt.Errorf("%w: undone config does not parse: %v", ErrUnportedRewrite, err)
	}
	mergedTree, err := configTree(next)
	if err != nil {
		return err
	}
	if err := undoEnsureNoNewDuplicates(mergedTree, latest, before); err != nil {
		return err
	}
	next = withUnownedOf(s.cfg, next)
	if Equal(next, s.cfg) {
		return nil
	}
	text, err := render(s.base, c.Base, s.seen, next)
	if err != nil {
		return fmt.Errorf("render %s: %w", s.path, err)
	}
	if err := s.commitLocked(ctx, text, next); err != nil {
		return err
	}
	s.hooks.AuditWrite(ctx, s.path, reloaded, next)
	return nil
}

func (s *Store) restoreIfExpected(ctx context.Context, expected, text []byte) (bool, error) {
	unlock, err := s.fs.LockExclusive(ctx, s.path+".lock")
	if err != nil {
		return false, fmt.Errorf("lock %s: %w", s.path, err)
	}
	defer func() { _ = unlock.Close() }()
	disk, err := s.readDisk(ctx)
	if err != nil {
		return false, err
	}
	if !sameDisk(disk, expected) {
		return false, nil
	}
	if text == nil {
		disk, err := s.readDisk(ctx)
		if err != nil {
			return false, err
		}
		if !sameDisk(disk, expected) {
			return false, nil
		}
		if err := s.fs.Remove(ctx, s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("remove %s: %w", s.path, err)
		}
		return true, nil
	}
	mode := fs.FileMode(0o600)
	if info, statErr := s.fs.Stat(ctx, s.path); statErr == nil {
		mode = info.Mode().Perm()
	}
	err = s.fs.WriteFileAtomicChecked(ctx, s.path, text, mode, func() error {
		disk, err := s.readDisk(ctx)
		if err != nil {
			return err
		}
		if !sameDisk(disk, expected) {
			return errChangedDuringRestore
		}
		return nil
	})
	if errors.Is(err, errChangedDuringRestore) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("write %s: %w", s.path, err)
	}
	return true, nil
}

func normalizeTree(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = normalizeTree(val)
		}
		return x
	case []map[string]any:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = normalizeTree(m)
		}
		return out
	case []any:
		for i, val := range x {
			x[i] = normalizeTree(val)
		}
		return x
	}
	return v
}

func cloneTree(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func configTree(c Config) (map[string]any, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return nil, err
	}
	m := map[string]any{}
	if _, err := toml.Decode(buf.String(), &m); err != nil {
		return nil, err
	}
	tree := normalizeTree(m).(map[string]any)
	if len(c.Agents.Projects) > 0 {
		agents, _ := tree["agents"].(map[string]any)
		if agents == nil {
			agents = map[string]any{}
			tree["agents"] = agents
		}
		projects, _ := agents["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
			agents["projects"] = projects
		}
		for key, files := range c.Agents.Projects {
			if len(files) == 0 {
				if v, present := projects[key]; !present || v == nil {
					projects[key] = []any{}
				}
			}
		}
	}
	return tree, nil
}

func configFromTree(m map[string]any) (Config, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(m); err != nil {
		return Config{}, err
	}
	return Parse(buf.Bytes())
}

func Tree(c Config) (map[string]any, error) { return configTree(c) }

func FromTree(m map[string]any) (Config, error) { return configFromTree(m) }
