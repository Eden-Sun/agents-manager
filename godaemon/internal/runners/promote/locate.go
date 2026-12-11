package promote

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Located struct {
	SessionID string
	Src       string
}

func CwdKey(cwd string) string {
	var b strings.Builder
	for _, r := range cwd {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func ConfigDirOf(env map[string]string, home string) (string, bool) {
	if home == "" {
		return "", false
	}
	if d := strings.TrimSpace(env["CLAUDE_CONFIG_DIR"]); d != "" {
		return config.ExpandHome(d, home), true
	}
	return home + "/.claude", true
}

func validSessionID(sid string) bool {
	for _, c := range sid {
		if !(c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-')) {
			return false
		}
	}
	return true
}

func refuse(reason string, extra map[string]any) error {
	return ports.NewLcConflict(reason, extra)
}

func ParseSessionFile(raw []byte, pid int64) (sid, cwd string, ok bool) {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return "", "", false
	}
	p, isNum := v["pid"].(float64)
	if !isNum || int64(p) != pid || float64(int64(p)) != p {
		return "", "", false
	}
	s, _ := v["sessionId"].(string)
	c, _ := v["cwd"].(string)
	s, c = strings.TrimSpace(s), strings.TrimSpace(c)
	if s == "" || c == "" || !validSessionID(s) {
		return "", "", false
	}
	return s, c, true
}

func LocateFromConfigDir(dir string, pid int64, readLimited func(path string) ([]byte, error)) (Located, bool) {
	raw, err := readLimited(filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", pid)))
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

func AddUnique(found []Located, l Located) []Located {
	for _, f := range found {
		if f.SessionID == l.SessionID {
			return found
		}
	}
	return append(found, l)
}

func PickLive(found []Located) (Located, error) {
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Located{}, refuse("session_not_found", map[string]any{"message": "找不到這顆子 agent 的 claude session（pane 裡沒有可對上的 claude 行程或 transcript）。"})
	}
	ids := make([]string, 0, len(found))
	for _, f := range found {
		ids = append(ids, f.SessionID)
	}
	return Located{}, refuse("session_ambiguous", map[string]any{"sessions": ids})
}

func NoPane() error {
	return refuse("session_not_found", map[string]any{"why": "no_pane"})
}

func PaneGone() error {
	return refuse("session_not_found", map[string]any{"why": "pane_gone", "message": "這顆子 agent 的 pane 已經不在，找不到它的 claude session。"})
}

func PickRecorded(sid string, transcript *string) (Located, error) {
	if transcript != nil {
		if st, err := os.Stat(*transcript); err == nil && st.Mode().IsRegular() {
			return Located{SessionID: sid, Src: *transcript}, nil
		}
	}
	return Located{}, refuse("session_not_found", map[string]any{"message": "子 agent 已經停了，而且沒有記到它的 claude session。"})
}

const RecordedSessionSQL = `SELECT native_session_id, transcript_path FROM runs
          WHERE bot_id = ? AND native_session_id IS NOT NULL AND native_session_id != '' AND transcript_path IS NOT NULL
          ORDER BY started_at DESC, rowid DESC LIMIT 1`

type FileIdentity struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}
