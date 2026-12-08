package lineage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	tailBytes     = 256 * 1024
	backwardBytes = 32 * 1024 * 1024
	localHost     = "local"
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

func parseTokenCount(line []byte) (total *usage, contextTokens int64, ok bool) {
	if !bytes.Contains(line, []byte(`"token_count"`)) {
		return nil, 0, false
	}
	var v struct {
		Type      string  `json:"type"`
		Timestamp *string `json:"timestamp"`
		Payload   struct {
			Type string `json:"type"`
			Info *struct {
				Last   map[string]json.RawMessage `json:"last_token_usage"`
				Total  map[string]json.RawMessage `json:"total_token_usage"`
				Window json.RawMessage            `json:"model_context_window"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &v) != nil || v.Type != "event_msg" || v.Payload.Type != "token_count" || v.Payload.Info == nil || v.Timestamp == nil {
		return nil, 0, false
	}
	if _, err := time.Parse(time.RFC3339Nano, *v.Timestamp); err != nil {
		return nil, 0, false
	}
	input, hasInput := integer(v.Payload.Info.Last["input_tokens"])
	if _, hasWindow := integer(v.Payload.Info.Window); !hasInput || !hasWindow {
		return nil, 0, false
	}
	if in, has := integer(v.Payload.Info.Total["input_tokens"]); has {
		cached, _ := integer(v.Payload.Info.Total["cached_input_tokens"])
		out, _ := integer(v.Payload.Info.Total["output_tokens"])
		total = &usage{in, cached, out}
	}
	return total, input, true
}

func integer(raw json.RawMessage) (int64, bool) {
	var n *int64
	if len(raw) == 0 || json.Unmarshal(raw, &n) != nil || n == nil {
		return 0, false
	}
	return *n, true
}

func lastTokenCount(text []byte) (*usage, int64, bool) {
	lines := bytes.Split(text, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if total, ctx, ok := parseTokenCount(lines[i]); ok {
			return total, ctx, true
		}
	}
	return nil, 0, false
}

func readRolloutTokens(path string) (usage, int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return usage{}, 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return usage{}, 0, false
	}
	var end int64
	for _, window := range []int64{tailBytes, backwardBytes} {
		upto := st.Size()
		if window == backwardBytes {
			upto = end
		}
		start := max(upto-window, 0)
		buf, err := io.ReadAll(io.NewSectionReader(f, start, upto-start))
		if err != nil {
			return usage{}, 0, false
		}
		if window == tailBytes {
			last := bytes.LastIndexByte(buf, '\n')
			buf = buf[:last+1]
			if last >= 0 {
				end = start + int64(last) + 1
			}
		}
		if start > 0 {
			if first := bytes.IndexByte(buf, '\n'); first >= 0 {
				buf = buf[first+1:]
			} else {
				buf = nil
			}
		}
		if total, ctx, ok := lastTokenCount(buf); ok {
			if total == nil {
				return usage{}, 0, false
			}
			return *total, ctx, true
		}
	}
	return usage{}, 0, false
}
