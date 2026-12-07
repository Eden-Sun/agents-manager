package baseline

import (
	"strings"
	"unicode"
)

type Issue struct {
	ID       string  `json:"id"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
	Note     *string `json:"note,omitempty"`
}

func trimEnd(s string) string {
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

func OSOf(out string) (string, bool) {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(trimEnd(l), "AM_BL os "); ok {
			v = strings.TrimSpace(v)
			return v, v != ""
		}
	}
	return "", false
}

func fields(line string) []string {
	return strings.SplitN(trimEnd(line), " ", 5)
}

func at(f []string, i int) (string, bool) {
	if i < len(f) {
		return f[i], true
	}
	return "", false
}

func isOne(f []string, i int) bool {
	v, ok := at(f, i)
	return ok && v == "1"
}

func issue(id, severity, message string) Issue {
	return Issue{ID: id, Severity: severity, Message: message}
}

func withNote(i Issue, note *string) Issue {
	i.Note = note
	return i
}

func Evaluate(out string, m *Manifest) ([]Issue, bool) {
	ended := false
	for _, l := range strings.Split(out, "\n") {
		if trimEnd(l) == "AM_BL end" {
			ended = true
			break
		}
	}
	if !ended {
		return nil, false
	}
	mac := false
	if os, ok := OSOf(out); ok && os == "Darwin" {
		mac = true
	}
	installed := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		f := fields(l)
		if len(f) >= 4 && f[0] == "AM_BL" && f[1] == "tool" && f[3] != "" {
			installed[f[2]] = true
		}
	}
	issues := []Issue{}
	claudeSettings := true
	codexConfig := true
	for _, l := range strings.Split(out, "\n") {
		f := fields(l)
		if len(f) < 2 || f[0] != "AM_BL" {
			continue
		}
		switch f[1] {
		case "tool":
			if len(f) < 3 {
				continue
			}
			if p, _ := at(f, 3); p == "" {
				sev, ok := severityOf(m.Tools, f[2])
				if !ok {
					continue
				}
				var note *string
				if t := findItem(m.Tools, f[2]); t != nil {
					note = t.Note
				}
				issues = append(issues, withNote(issue("tool."+f[2], sev, "缺工具 "+f[2]+"（登入 shell 的 PATH 找不到）"), note))
			}
		case "claude-file":
			if len(f) < 5 {
				continue
			}
			present := isOne(f, 4)
			if f[3] == "settings.json" {
				claudeSettings = present
			}
			item := findItem(m.ClaudeFiles, f[3])
			skipped := item != nil && item.OnlyIfTool != nil && !installed[*item.OnlyIfTool]
			if !present && !skipped {
				var note *string
				if item != nil {
					note = item.Note
				}
				sev := severityOrWarn(m.ClaudeFiles, f[3])
				issues = append(issues, withNote(issue("claude."+f[2]+"."+f[3], sev, "claude 身份 "+f[2]+"：缺 "+f[3]), note))
			}
		case "claude-key":
			if len(f) < 5 {
				continue
			}
			v, _ := at(f, 4)
			if claudeSettings && v == "x" {
				issues = append(issues, issue("claude."+f[2]+".settings.json:json", Critical, "claude 身份 "+f[2]+"：settings.json 不是合法 JSON，裡面有沒有那些鍵看不出來"))
			} else if claudeSettings && v != "?" && !isOne(f, 4) {
				key := findClaudeKey(m.ClaudeKeys, f[3])
				sev, note := Warn, (*string)(nil)
				if key != nil {
					sev, note = key.Severity, key.Note
				}
				issues = append(issues, withNote(issue("claude."+f[2]+".settings.json:"+f[3], sev, "claude 身份 "+f[2]+"：settings.json 沒有 "+f[3]), note))
			}
		case "claude-plugin":
			if len(f) < 5 {
				continue
			}
			if mac && claudeSettings && contains(m.MacOnlyPlugins, f[3]) && !isOne(f, 4) {
				issues = append(issues, issue("claude."+f[2]+".plugin:"+f[3], Warn, "claude 身份 "+f[2]+"：沒有啟用 "+f[3]+" plugin（Mac 專用）"))
			}
		case "codex-file":
			if len(f) < 4 {
				continue
			}
			present := isOne(f, 3)
			if f[2] == "config.toml" {
				codexConfig = present
			}
			if !present {
				sev := severityOrWarn(m.CodexFiles, f[2])
				issues = append(issues, issue("codex."+f[2], sev, "codex：缺 "+f[2]))
			}
		case "codex-key":
			if len(f) < 4 {
				continue
			}
			if codexConfig && !isOne(f, 3) {
				sev := Warn
				if k := findCodexKey(m.CodexKeys, f[2]); k != nil {
					sev = k.Severity
				}
				issues = append(issues, issue("codex.config.toml:"+f[2], sev, "codex：config.toml 沒有 "+f[2]))
			}
		case "herdr-file":
			if len(f) < 4 {
				continue
			}
			if !isOne(f, 3) {
				sev := severityOrWarn(m.HerdrFiles, f[2])
				issues = append(issues, issue("herdr."+f[2], sev, "herdr：缺 "+f[2]))
			}
		case "agy-rtk":
			if len(f) >= 3 && f[2] == "0" && m.AgyRTK != "" {
				issues = append(issues, withNote(issue("agy.rtk_rewrite", m.AgyRTK, "agy：shell 指令的 rtk 改寫還沒啟用"), strPtr("agy 的 shell 指令不會自動改寫成 rtk（省 token）")))
			}
		case "gitconfig-token":
			if len(f) >= 3 && isOne(f, 2) {
				issues = append(issues, issue("gitconfig.token", Warn, "~/.gitconfig 內嵌帶密碼的網址（只報有，不顯示內容）"))
			}
		}
	}
	return dedupe(issues), true
}

func strPtr(s string) *string {
	return &s
}

func severityOrWarn(table []Item, name string) string {
	if sev, ok := severityOf(table, name); ok {
		return sev
	}
	return Warn
}

func findItem(table []Item, name string) *Item {
	for i := range table {
		if table[i].Name == name {
			return &table[i]
		}
	}
	return nil
}

func findCodexKey(table []CodexKey, key string) *CodexKey {
	for i := range table {
		if table[i].Key == key {
			return &table[i]
		}
	}
	return nil
}

func findClaudeKey(table []ClaudeKey, name string) *ClaudeKey {
	for i := range table {
		if table[i].Name == name {
			return &table[i]
		}
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func dedupe(in []Issue) []Issue {
	seen := map[string]bool{}
	out := in[:0]
	for _, i := range in {
		if !seen[i.ID] {
			seen[i.ID] = true
			out = append(out, i)
		}
	}
	return out
}
