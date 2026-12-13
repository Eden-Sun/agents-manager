package lineage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

var toolCache atomic.Pointer[tools.Cache]

func ConfigureTools(c *tools.Cache) { toolCache.Store(c) }

func ResetTools() { toolCache.Store(nil) }

type usage struct {
	input, cached, output int64
}

func localIdentityEnv(dataDir, name string) (env map[string]string, known bool) {
	cfg, err := config.Load(dataDir)
	if err != nil {
		return nil, false
	}
	var shell []tools.Identity
	detected := false
	if c := toolCache.Load(); c != nil {
		shell, detected = c.ShellIdentities(tools.LocalHost)
	}
	id, found := tools.IdentityForHost(tools.IdentitiesForHost(cfg.Identities, tools.LocalHost, shell, detected), name)
	return id.Env, found || detected
}

func rolloutHomes(ctx context.Context, ro *sql.DB, dataDir, projectID, sessionID string) ([]string, bool) {
	var host, envJSON string
	var identity sql.NullString
	err := ro.QueryRowContext(ctx, `SELECT p.host, b.identity, b.env_json FROM runs r
		JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
		WHERE r.native_session_id = ? AND b.project_id = ?
		ORDER BY r.started_at DESC, r.rowid DESC LIMIT 1`, sessionID, projectID).Scan(db.StrictDests(&host, &identity, &envJSON)...)
	home, _ := os.UserHomeDir()
	if errors.Is(err, sql.ErrNoRows) {
		var homes []string
		if v := os.Getenv("CODEX_HOME"); v != "" {
			homes = append(homes, v)
		}
		if def := filepath.Join(home, ".codex"); home != "" && !slices.Contains(homes, def) {
			homes = append(homes, def)
		}
		return homes, true
	}
	if err != nil {
		return nil, false
	}
	if host != tools.LocalHost || home == "" {
		return nil, true
	}
	var env map[string]string
	if json.Unmarshal([]byte(envJSON), &env) != nil {
		env = nil
	}
	value, set := env["CODEX_HOME"]
	if !set && identity.String != "" {
		idEnv, known := localIdentityEnv(dataDir, identity.String)
		if !known {
			return nil, false
		}
		value = idEnv["CODEX_HOME"]
	}
	if value = strings.TrimSpace(value); value == "" {
		return []string{home + "/.codex"}, true
	}
	return []string{config.ExpandHome(value, home)}, true
}

func childrenNewestFirst(dir string) []string {
	entries, _ := os.ReadDir(dir)
	out := make([]string, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		out = append(out, filepath.Join(dir, entries[i].Name()))
	}
	return out
}

func subdirs(dir string) []string {
	return slices.DeleteFunc(childrenNewestFirst(dir), func(p string) bool {
		st, err := os.Stat(p)
		return err != nil || !st.IsDir()
	})
}

func sessionLog(codexHome, sessionID string) string {
	id := strings.TrimSpace(sessionID)
	if id == "" || strings.IndexFunc(id, func(r rune) bool { return r > 127 || !(isASCIIAlnum(byte(r)) || r == '-') }) >= 0 {
		return ""
	}
	root, err := filepath.EvalSymlinks(filepath.Join(codexHome, "sessions"))
	if err != nil {
		return ""
	}
	suffix := "-" + id + ".jsonl"
	for _, year := range subdirs(root) {
		for _, month := range subdirs(year) {
			for _, day := range subdirs(month) {
				found := ""
				var at time.Time
				for _, p := range childrenNewestFirst(day) {
					name := filepath.Base(p)
					st, err := os.Stat(p)
					if err != nil || !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, suffix) {
						continue
					}
					if found == "" || st.ModTime().After(at) {
						found, at = p, st.ModTime()
					}
				}
				if found == "" {
					continue
				}
				real, err := filepath.EvalSymlinks(found)
				if err != nil {
					return ""
				}
				st, err := os.Stat(real)
				if err != nil || !st.Mode().IsRegular() || !strings.HasPrefix(real, root+string(filepath.Separator)) {
					return ""
				}
				return real
			}
		}
	}
	return ""
}
