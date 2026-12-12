//go:build unix

package promote

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

type SaveStep func(string, map[string]any) error

type Staged struct {
	Dest           string            `json:"dest"`
	Source         string            `json:"source"`
	Created        []string          `json:"created"`
	SourceIdentity *FileIdentity     `json:"source_identity"`
	DestIdentity   *FileIdentity     `json:"staged_identity"`
	SideIdentity   *FileIdentity     `json:"side_identity"`
	Next           *FileIdentity     `json:"next_identity"`
	Saved          map[string]string `json:"preserved"`
	Payload        map[string]any    `json:"-"`
	Save           SaveStep          `json:"-"`
}

func LoadStaged(p map[string]any, save SaveStep) (*Staged, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	s := &Staged{Payload: p, Save: save}
	if err = json.Unmarshal(raw, s); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Staged) record(step string) error {
	p := s.Payload
	p["source_identity"], p["staged_identity"], p["side_identity"], p["next_identity"] = s.SourceIdentity, s.DestIdentity, s.SideIdentity, s.Next
	p["created"], p["preserved"] = s.Created, s.Saved
	return s.Save(step, p)
}

func identityAt(parent *os.File, name string, dir bool) (FileIdentity, error) {
	open := fsbound.OpenEntry
	if dir {
		open = fsbound.OpenDirEntry
	}
	f, err := open(parent, name)
	if err != nil {
		return FileIdentity{}, err
	}
	defer f.Close()
	return fileIdentity(f)
}

func (s *Staged) plan(path string) string {
	if s.Saved == nil {
		s.Saved = make(map[string]string)
	}
	name := filepath.Base(path) + ".preserved-" + db.NewULID()
	s.Saved[path] = name
	return name
}

func (s *Staged) Preserve(allow func(string) error) ([]string, error) {
	if err := s.record("preserve"); err != nil {
		return nil, err
	}
	var paths []string
	var failures []error
	for i := len(s.Created) - 1; i >= 0; i-- {
		path := s.Created[i]
		saved, err := s.preserveOne(path, allow)
		if err != nil {
			slog.Warn("promote copy left in place for retry", "path", path, "error", err)
			failures = append(failures, fmt.Errorf("%s: %w", path, err))
		} else {
			paths = append(paths, saved)
		}
	}
	return paths, errors.Join(failures...)
}

func (s *Staged) preserveOne(path string, allow func(string) error) (string, error) {
	if err := allow(path); err != nil {
		return "", err
	}
	dir := path != s.Dest
	want := s.DestIdentity
	if dir {
		want = s.SideIdentity
	}
	if want == nil || s.SourceIdentity == nil || *want == *s.SourceIdentity || path == s.Source || path == strings.TrimSuffix(s.Source, ".jsonl") || (dir && path != strings.TrimSuffix(s.Dest, ".jsonl")) {
		return "", errors.New("missing or unsafe staged identity")
	}
	config, parts, err := transcriptParts(s.Dest)
	if err != nil {
		return "", err
	}
	parent, err := fsbound.OpenBoundDir(config, parts, nil)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	base := filepath.Base(path)
	for tries := 0; tries < 32; tries++ {
		name := s.Saved[path]
		if name == "" {
			name = s.plan(path)
			if err := s.record("preserve"); err != nil {
				return "", err
			}
		}
		if filepath.Base(name) != name || !strings.HasPrefix(name, base+".preserved-") || strings.HasSuffix(name, ".jsonl") {
			return "", errors.New("invalid preservation name")
		}
		saved := filepath.Join(filepath.Dir(path), name)
		if err := allow(saved); err != nil {
			return "", err
		}
		matches := func(id FileIdentity) bool {
			return id == *want || (!dir && s.Next != nil && id == *s.Next && id != *s.SourceIdentity)
		}
		if id, e := identityAt(parent, name, dir); e == nil && matches(id) {
			return saved, nil
		}
		current, e := identityAt(parent, base, dir)
		if e != nil {
			return "", e
		}
		if !matches(current) {
			return "", errors.New("staged entry replaced")
		}
		err = fsbound.RenameExclusiveIn(parent, base, name)
		if errors.Is(err, os.ErrExist) {
			delete(s.Saved, path)
			continue
		}
		if err != nil {
			return "", err
		}
		moved, e := identityAt(parent, name, dir)
		if e != nil || moved != current {
			restore := fsbound.RenameExclusiveIn(parent, name, base)
			return "", fmt.Errorf("entry changed during preservation at %s (restore: %v)", saved, restore)
		}
		return saved, nil
	}
	return "", errors.New("preservation name collisions")
}
