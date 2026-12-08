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
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	localHost = "local"
)

type usage struct {
	input, cached, output int64
}

func expandHome(value, home string) string {
	out := value
	if value == "~" {
		out = home
	} else if rest, ok := strings.CutPrefix(value, "~/"); ok {
		out = home + "/" + rest
	}
	out = strings.ReplaceAll(out, "${HOME}", home)
	var b strings.Builder
	for i := 0; i < len(out); {
		if strings.HasPrefix(out[i:], "$HOME") && (i+5 == len(out) || !(isASCIIAlnum(out[i+5]) || out[i+5] == '_')) {
			b.WriteString(home)
			i += 5
			continue
		}
		b.WriteByte(out[i])
		i++
	}
	return b.String()
}

func configIdentityEnv(dataDir, name string) (map[string]string, bool) {
	cfg, err := config.Load(dataDir)
	if err != nil {
		return nil, false
	}
	for _, hostless := range []bool{false, true} {
		for _, id := range cfg.Identities {
			host := strings.TrimSpace(id.Host)
			if id.Name == name && (host == "") == hostless && (hostless || host == localHost) {
				return id.Env, true
			}
		}
	}
	return nil, false
}

func rolloutHomes(ctx context.Context, ro *sql.DB, dataDir, projectID, sessionID string) ([]string, bool) {
	var host, envJSON string
	var identity sql.NullString
	err := ro.QueryRowContext(ctx, `SELECT p.host, b.identity, b.env_json FROM runs r
		JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
		WHERE r.native_session_id = ? AND b.project_id = ?
		ORDER BY r.started_at DESC, r.rowid DESC LIMIT 1`, sessionID, projectID).Scan(&host, &identity, &envJSON)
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
	if host != localHost || home == "" {
		return nil, true
	}
	var env map[string]string
	if json.Unmarshal([]byte(envJSON), &env) != nil {
		env = nil
	}
	value, set := env["CODEX_HOME"]
	if !set && identity.String != "" {
		idEnv, found := configIdentityEnv(dataDir, identity.String)
		if !found {
			return nil, false
		}
		value = idEnv["CODEX_HOME"]
	}
	if value = strings.TrimSpace(value); value == "" {
		return []string{home + "/.codex"}, true
	}
	return []string{expandHome(value, home)}, true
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
