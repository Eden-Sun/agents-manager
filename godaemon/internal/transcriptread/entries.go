package transcriptread

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const originTail = 512 * 1024

func entry(line string) (map[string]any, bool) {
	v, err := serdejson.DecodeAny(line)
	if err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func partsText(content any) (string, bool) {
	switch c := content.(type) {
	case string:
		return c, true
	case []any:
		var parts []string
		for _, p := range c {
			if object(p)["type"] != "text" {
				return "", false
			}
			if t, ok := object(p)["text"].(string); ok {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n"), true
	}
	return "", false
}

func IsCLIEcho(text string) bool {
	head := strings.TrimLeftFunc(text, unicode.IsSpace)
	return slices.ContainsFunc([]string{"<command-name>", "<command-message>", "<command-args>", "<local-command-", "<system-reminder>", "<task-notification>", "Caveat: The messages below"},
		func(p string) bool { return strings.HasPrefix(head, p) })
}

func ScheduledTask(m map[string]any) (string, bool) {
	taskID, _ := m["scheduledTaskId"].(string)
	if v, _ := m["turnOrigin"].(string); v == "scheduled" {
		return taskID, true
	}
	if v, _ := m["wakeupSource"].(string); v != "" {
		return taskID, true
	}
	if ps, _ := m["promptSource"].(string); ps == "system" && taskID != "" {
		return taskID, true
	}
	return "", false
}

type ScheduledRow struct {
	PromptID string
	TaskID   string
	Text     string
	At       string
}

func ScheduledRows(log string) []ScheduledRow {
	var out []ScheduledRow
	for _, line := range strings.Split(log, "\n") {
		v, ok := entry(line)
		if !ok || v["type"] != "user" {
			continue
		}
		taskID, scheduled := ScheduledTask(v)
		if !scheduled {
			continue
		}
		text, ok := partsText(object(v["message"])["content"])
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		id, _ := v["promptId"].(string)
		at, _ := v["timestamp"].(string)
		out = append(out, ScheduledRow{PromptID: id, TaskID: taskID, Text: text, At: at})
	}
	return out
}

func ScheduledByPromptID(log, promptID string) (ScheduledRow, bool) {
	if promptID == "" {
		return ScheduledRow{}, false
	}
	for _, r := range ScheduledRows(log) {
		if r.PromptID == promptID {
			return r, true
		}
	}
	return ScheduledRow{}, false
}

func ScheduledContent(text, taskID, at string) string {
	body, err := json.Marshal(struct {
		Type            string `json:"type"`
		Text            string `json:"text"`
		ScheduledTaskID string `json:"scheduled_task_id,omitempty"`
		At              string `json:"at,omitempty"`
	}{Type: "scheduled", Text: text, ScheduledTaskID: taskID, At: at})
	if err != nil {
		return ""
	}
	return string(body)
}

func UserText(line string) (string, bool) {
	v, ok := entry(line)
	if !ok || v["type"] != "user" {
		return "", false
	}
	for _, flag := range []string{"isMeta", "isSidechain", "isCompactSummary", "isVisibleInTranscriptOnly"} {
		if v[flag] == true {
			return "", false
		}
	}
	if _, scheduled := ScheduledTask(v); scheduled {
		return "", false
	}
	raw, ok := partsText(object(v["message"])["content"])
	if !ok || IsCLIEcho(raw) {
		return "", false
	}
	return raw, true
}

type Origin struct {
	Kind      string
	Timestamp *string
}

func StarterOrigin(log string) (Origin, bool) {
	lines := strings.Split(log, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		v, ok := entry(lines[i])
		if !ok || v["type"] != "user" {
			continue
		}
		kind, ok := object(v["origin"])["kind"].(string)
		if !ok {
			continue
		}
		o := Origin{Kind: kind}
		if at, ok := v["timestamp"].(string); ok {
			o.Timestamp = &at
		}
		return o, true
	}
	return Origin{}, false
}

func StarterOriginAt(ctx context.Context, files ports.LocalFS, path string) (Origin, bool) {
	log, ok := ReadTail(ctx, files, path, originTail)
	if !ok {
		return Origin{}, false
	}
	return StarterOrigin(log)
}

func StartedByCLI(ctx context.Context, files ports.LocalFS, roots Roots, kind, path string) bool {
	if kinds.Harness(kind) != "claude" || path == "" || !LocalAllowedFor(ctx, files, roots, path) {
		return false
	}
	o, ok := StarterOriginAt(ctx, files, path)
	return ok && o.Kind != "human"
}

func children(ctx context.Context, files ports.LocalFS, dir string) []string {
	entries, err := files.ReadDir(ctx, dir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, join(dir, e.Name()))
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}

func subdirs(ctx context.Context, files ports.LocalFS, dir string) []string {
	return slices.DeleteFunc(children(ctx, files, dir), func(p string) bool {
		info, err := files.Stat(ctx, p)
		return err != nil || !info.IsDir()
	})
}

func CodexSessionLog(ctx context.Context, files ports.LocalFS, codexHome, sessionID string) (string, bool) {
	id := strings.TrimSpace(sessionID)
	if id == "" || strings.ContainsFunc(id, func(r rune) bool {
		return !(r == '-' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'))
	}) {
		return "", false
	}
	root, err := files.Canonicalize(ctx, join(codexHome, "sessions"))
	if err != nil {
		return "", false
	}
	suffix := "-" + id + ".jsonl"
	for _, year := range subdirs(ctx, files, root) {
		for _, month := range subdirs(ctx, files, year) {
			for _, day := range subdirs(ctx, files, month) {
				newest, newestAt := "", int64(0)
				for _, p := range children(ctx, files, day) {
					name := p[strings.LastIndexByte(p, '/')+1:]
					if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, suffix) {
						continue
					}
					info, err := files.Stat(ctx, p)
					if err != nil {
						continue
					}
					if at := info.ModTime().UnixNano(); newest == "" || at > newestAt {
						newest, newestAt = p, at
					}
				}
				if newest == "" {
					continue
				}
				real, err := files.Canonicalize(ctx, newest)
				if err != nil {
					return "", false
				}
				info, err := files.Stat(ctx, real)
				if err != nil || !info.Mode().IsRegular() || !under(real, root) {
					return "", false
				}
				return real, true
			}
		}
	}
	return "", false
}
