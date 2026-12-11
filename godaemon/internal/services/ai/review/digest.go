package review

import (
	"encoding/json"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func TriageDigest(row triageledger.Row) (string, bool) {
	if len(row.Verdicts) == 0 || strings.TrimSpace(string(row.Verdicts)) == "null" {
		return "", false
	}
	var list []map[string]any
	var obj map[string]json.RawMessage
	if json.Unmarshal(row.Verdicts, &obj) == nil {
		raw, ok := obj["verdicts"]
		if !ok || json.Unmarshal(raw, &list) != nil {
			return "", false
		}
	} else if json.Unmarshal(row.Verdicts, &list) != nil {
		return "", false
	}
	str := func(v map[string]any, k string) string {
		s, _ := v[k].(string)
		return s
	}
	var lines []string
	for _, v := range list {
		verdict := str(v, "verdict")
		if verdict == "" || verdict == "none" {
			continue
		}
		id := str(v, "entry_id")
		text := ""
		for _, e := range row.Entries {
			if e.ID == id {
				text = Clip(e.Text, 200)
				break
			}
		}
		reason := strings.TrimSpace(str(v, "reason"))
		module := strings.TrimSpace(str(v, "module"))
		line := "[" + verdict + "] " + text + " — " + reason
		if module != "" && module != "none" {
			line += "（" + module + "）"
		}
		lines = append(lines, line)
		if len(lines) >= MaxTriageLines {
			break
		}
	}
	return strings.Join(lines, "\n"), len(lines) > 0
}
