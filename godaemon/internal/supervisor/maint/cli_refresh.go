package maint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	cliName      = "agm"
	cliMaxBytes  = 64 << 20
	cliMode      = fs.FileMode(0o755)
	cliStaleKind = "agm_cli_stale"
	cliStaleHint = "CLI 沒更新：修好目錄權限後重啟 daemon，或手動把 scripts/agm.py 裝成 bin/agm"
)

type CLIOutcome string

const (
	CLISkipped   CLIOutcome = "skipped"
	CLIUnchanged CLIOutcome = "unchanged"
	CLIRefreshed CLIOutcome = "refreshed"
)

type CLIRefresh struct {
	Outcome CLIOutcome
	OldHash *string
	NewHash string
	Backup  *string
}

type RoleDir struct {
	Role store.Role
	Dir  string
}

type DefaultDirs struct {
	Patrol    string
	Responder string
}

type RoleCLIStatus struct {
	Role          string  `json:"role"`
	Dir           string  `json:"dir"`
	Path          string  `json:"path"`
	InstalledHash *string `json:"installed_hash"`
	State         string  `json:"state"`
}

type CLIStatus struct {
	EmbeddedHash string          `json:"embedded_hash"`
	Roles        []RoleCLIStatus `json:"roles"`
}

type RoleRefresh struct {
	Role    string `json:"role"`
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
}

func ShortHash(content []byte) string {
	h := fnv.New64a()
	_, _ = h.Write(content)
	return fmt.Sprintf("%016x", h.Sum64())[:12]
}

func InstallExecutable(ctx context.Context, fsys ports.LocalFS, path string, contents []byte) error {
	return fsys.WriteFileAtomic(ctx, path, contents, cliMode)
}

func RefreshCLI(ctx context.Context, fsys ports.LocalFS, dir, embedded string) (CLIRefresh, error) {
	binDir := filepath.Join(dir, "bin")
	if st, err := fsys.Stat(ctx, binDir); err != nil || !st.IsDir() {
		return CLIRefresh{Outcome: CLISkipped}, nil
	}
	bin := filepath.Join(binDir, cliName)
	newHash := ShortHash([]byte(embedded))
	old, found, err := readOptional(ctx, fsys, bin)
	if err != nil {
		return CLIRefresh{}, err
	}
	if found && bytes.Equal(old, []byte(embedded)) {
		st, err := fsys.Stat(ctx, bin)
		if err != nil {
			return CLIRefresh{}, err
		}
		if st.Mode().Perm() == cliMode {
			return CLIRefresh{Outcome: CLIUnchanged, NewHash: newHash}, nil
		}
		if err := InstallExecutable(ctx, fsys, bin, []byte(embedded)); err != nil {
			return CLIRefresh{}, err
		}
		return CLIRefresh{Outcome: CLIRefreshed, OldHash: &newHash, NewHash: newHash}, nil
	}
	var oldHash, backup *string
	if found {
		h := ShortHash(old)
		oldHash = &h
		st, err := fsys.Stat(ctx, bin)
		if err != nil {
			return CLIRefresh{}, err
		}
		name := "agm.bak-" + h
		bakPath := filepath.Join(binDir, name)
		if _, err := fsys.Stat(ctx, bakPath); err != nil {
			if err := fsys.WriteFileAtomic(ctx, bakPath, old, st.Mode().Perm()); err != nil {
				return CLIRefresh{}, err
			}
		}
		backup = &name
	}
	if err := InstallExecutable(ctx, fsys, bin, []byte(embedded)); err != nil {
		return CLIRefresh{}, err
	}
	return CLIRefresh{Outcome: CLIRefreshed, OldHash: oldHash, NewHash: newHash, Backup: backup}, nil
}

func readOptional(ctx context.Context, fsys ports.LocalFS, path string) ([]byte, bool, error) {
	b, err := fsys.ReadFile(ctx, path, cliMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

func ConfiguredRoleDirs(ctx context.Context, s *db.CoreStore, def DefaultDirs) []RoleDir {
	var out []RoleDir
	if sup, err := store.GetOrInit(ctx, s); err != nil {
		slog.Warn("could not read the patrol row for the CLI refresh", "error", err)
	} else if sup.BotID != nil {
		out = append(out, RoleDir{Role: store.RolePatrol, Dir: dirOr(sup.Cwd, def.Patrol)})
	}
	if r, err := store.GetRole(ctx, s, store.RoleResponder); err != nil {
		slog.Warn("could not read the responder row for the CLI refresh", "error", err)
	} else if r != nil && r.BotID != nil {
		out = append(out, RoleDir{Role: store.RoleResponder, Dir: dirOr(r.Cwd, def.Responder)})
	}
	return out
}

func dirOr(cwd *string, fallback string) string {
	if cwd != nil {
		return *cwd
	}
	return fallback
}

func Status(ctx context.Context, fsys ports.LocalFS, dirs []RoleDir, embedded string) CLIStatus {
	embHash := ShortHash([]byte(embedded))
	out := CLIStatus{EmbeddedHash: embHash, Roles: []RoleCLIStatus{}}
	for _, d := range dirs {
		binDir := filepath.Join(d.Dir, "bin")
		path := filepath.Join(binDir, cliName)
		var installed *string
		if b, found, err := readOptional(ctx, fsys, path); err == nil && found {
			h := ShortHash(b)
			installed = &h
		}
		executable := false
		if st, err := fsys.Stat(ctx, path); err == nil {
			executable = st.Mode().Perm() == cliMode
		}
		state := "not_set_up"
		switch {
		case installed != nil && *installed == embHash && executable:
			state = "ok"
		case installed != nil:
			state = "stale"
		case isDir(ctx, fsys, binDir):
			state = "missing"
		}
		out.Roles = append(out.Roles, RoleCLIStatus{
			Role:          d.Role.AsStr(),
			Dir:           d.Dir,
			Path:          path,
			InstalledHash: installed,
			State:         state,
		})
	}
	return out
}

func isDir(ctx context.Context, fsys ports.LocalFS, path string) bool {
	st, err := fsys.Stat(ctx, path)
	return err == nil && st.IsDir()
}

func RefreshWith(ctx context.Context, s *db.CoreStore, fsys ports.LocalFS, dirs []RoleDir, embedded string) []RoleRefresh {
	out := []RoleRefresh{}
	for _, d := range dirs {
		role := d.Role.AsStr()
		res, err := RefreshCLI(ctx, fsys, d.Dir, embedded)
		if err == nil {
			if res.Outcome == CLIRefreshed {
				slog.Info("refreshed the installed bin/agm", "role", role, "new", res.NewHash)
			}
			out = append(out, RoleRefresh{Role: role, Outcome: string(res.Outcome)})
			continue
		}
		newHash := ShortHash([]byte(embedded))
		slog.Warn("could not refresh bin/agm; the installed CLI is stale", "role", role, "dir", d.Dir, "error", err)
		out = append(out, RoleRefresh{Role: role, Outcome: "failed", Error: err.Error()})
		payload := map[string]any{
			"role":          role,
			"path":          filepath.Join(d.Dir, "bin", cliName),
			"embedded_hash": newHash,
			"error":         err.Error(),
			"action":        cliStaleHint,
		}
		key := fmt.Sprintf("%s:%s:%s", cliStaleKind, role, newHash)
		if _, _, perr := supervisorinbox.PushInbox(ctx, s, key, cliStaleKind, nil, nil, nil, payload); perr != nil {
			slog.Warn("could not record the stale CLI in the inbox", "role", role, "error", perr)
		}
	}
	return out
}
