package muse

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

type HookEvent struct {
	Name  string
	Async bool
}

var Events = [...]HookEvent{
	{"SessionStart", false},
	{"UserPromptSubmit", false},
	{"Stop", false},
	{"StopFailure", false},
	{"Notification", false},
	{"Interrupt", true},
	{"SessionEnd", false},
}

var LocalOnlyEvents = [...]string{"PostLLMCall"}

var postLLMKeep = [...]string{"hook_event_name", "session_id", "turn_id", "prompt_id", "model", "usage"}

const (
	CarriedUserText    = "agm_user_text"
	StopFollowupPrefix = "muse-stop-followup:"
	HooksFile          = "muse-hooks.json"
	RunEnvDir          = "muse-hook-env"

	hookTimeoutSecs = 5
	sessionLogTail  = 2 * 1024 * 1024
)

func RunEnvPath(botDir, runID string) (string, error) {
	if runID == "" {
		return "", errors.New("muse hooks need the run id from the pane environment")
	}
	for _, c := range runID {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == '_') {
			return "", errors.New("muse hooks need the run id from the pane environment")
		}
	}
	return botDir + "/" + RunEnvDir + "/" + runID, nil
}

func RunHooksPath(botDir, runID string) (string, error) {
	if _, err := RunEnvPath(botDir, runID); err != nil {
		return "", err
	}
	return botDir + "/" + runID + "-" + HooksFile, nil
}

func HooksConfig(command string, local bool) map[string]any {
	entry := func(async bool) []any {
		h := map[string]any{"type": "command", "command": command, "timeout": hookTimeoutSecs}
		if async {
			h["async"] = true
		}
		return []any{map[string]any{"hooks": []any{h}}}
	}
	out := map[string]any{}
	for _, e := range Events {
		out[e.Name] = entry(e.Async)
	}
	if local {
		for _, name := range LocalOnlyEvents {
			out[name] = entry(false)
		}
	}
	return out
}

func HooksJSON(command string, local bool) (string, error) {
	return serdejson.MarshalString(HooksConfig(command, local))
}

func HookArgs(hooksFile string) []string {
	return []string{"-c", "hooks=@" + hooksFile}
}

func Normalize(payload any) {
	obj, ok := payload.(map[string]any)
	if !ok {
		return
	}
	if _, has := obj["prompt_id"]; !has {
		if turn, ok := strAt(obj, "turn_id"); ok {
			obj["prompt_id"] = turn
		}
	}
	if name, _ := strAt(obj, "hook_event_name"); name == "PostLLMCall" {
		for k := range obj {
			if !slices.Contains(postLLMKeep[:], k) {
				delete(obj, k)
			}
		}
	}
}

func IsBackgroundThread(thread, session string) bool {
	t, s := strings.TrimSpace(thread), strings.TrimSpace(session)
	return t != "" && s != "" && t != s
}

func IsOversizedLLMCall(text string, truncated bool) bool {
	return truncated && strings.Contains(text, `"PostLLMCall"`)
}

func join(base, name string) string {
	if base == "" || os.IsPathSeparator(base[len(base)-1]) {
		return base + name
	}
	return base + string(filepath.Separator) + name
}

func DataDir(xdgDataHome string, home *string) (string, bool) {
	if d := strings.TrimSpace(xdgDataHome); filepath.IsAbs(d) {
		return join(d, "muse"), true
	}
	if home == nil {
		return "", false
	}
	return join(*home, ".local/share/muse"), true
}

func isSessionID(id string) bool {
	return id != "" && len(id) <= 64 && allBytes(id, func(c byte) bool {
		return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '-'
	})
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func isRegular(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func subdirsDesc(dir string) []string {
	entries, _ := os.ReadDir(dir)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(b.Name(), a.Name()) })
	out := []string{}
	for _, e := range entries {
		if p := join(dir, e.Name()); isDir(p) {
			out = append(out, p)
		}
	}
	return out
}

func SessionLog(museDir, sessionID string) (string, bool) {
	if !isSessionID(sessionID) {
		return "", false
	}
	for _, year := range subdirsDesc(join(museDir, "sessions")) {
		for _, month := range subdirsDesc(year) {
			for _, day := range subdirsDesc(month) {
				if p := join(join(day, sessionID), "session.jsonl"); isRegular(p) {
					return p, true
				}
			}
		}
	}
	return "", false
}

func startedPrompt(line, turnID string) (string, bool) {
	v, ok := decodeJSON(line)
	if !ok {
		return "", false
	}
	if ty, _ := strAt(v, "payload_type"); ty != "runtime.session" {
		return "", false
	}
	p, _ := lookup(v, "payload")
	if kind, _ := strAt(p, "kind"); kind != "run" {
		return "", false
	}
	if run, ok := strAt(p, "run_id"); !ok || run != turnID {
		return "", false
	}
	ev, _ := lookup(p, "event")
	if kind, _ := strAt(ev, "kind"); kind != "started" {
		return "", false
	}
	prompt, _ := strAt(ev, "prompt")
	prompt = strings.TrimSpace(prompt)
	return prompt, prompt != ""
}

func PromptOfTurn(tail, turnID string) (string, bool) {
	for _, line := range slices.Backward(strings.Split(tail, "\n")) {
		if prompt, ok := startedPrompt(line, turnID); ok {
			return prompt, true
		}
	}
	return "", false
}

func Enrich(payload any, museDir string) {
	Normalize(payload)
	obj, ok := payload.(map[string]any)
	if !ok || museDir == "" {
		return
	}
	if name, _ := strAt(obj, "hook_event_name"); name != "Stop" {
		return
	}
	if _, has := obj[CarriedUserText]; has {
		return
	}
	session, hasSession := strAt(obj, "session_id")
	turn, hasTurn := strAt(obj, "turn_id")
	if !hasSession || !hasTurn {
		return
	}
	path, ok := SessionLog(museDir, session)
	if !ok {
		return
	}
	tail, err := agy.ReadTail(path, sessionLogTail)
	if err != nil {
		return
	}
	if prompt, ok := PromptOfTurn(utf8lossy.String([]byte(tail)), turn); ok {
		obj[CarriedUserText] = prompt
	}
}
