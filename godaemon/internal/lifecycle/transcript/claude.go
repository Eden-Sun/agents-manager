package transcript

import (
	"context"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const claudeLogMark = "---AM-CLAUDE-LOG---"

func flagTrue(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}

func isCLIWrittenRow(m map[string]any) bool {
	return flagTrue(m, "isCompactSummary") || flagTrue(m, "isVisibleInTranscriptOnly")
}

func partsText(content any) (string, bool) {
	switch c := content.(type) {
	case string:
		return c, true
	case []any:
		var parts []string
		for _, p := range c {
			m, _ := p.(map[string]any)
			if ty, _ := m["type"].(string); ty != "text" {
				return "", false
			}
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n"), true
	}
	return "", false
}

func partsTextLossy(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, p := range c {
			m, _ := p.(map[string]any)
			if ty, _ := m["type"].(string); ty != "text" {
				continue
			}
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func IsCLIEcho(text string) bool {
	head := strings.TrimLeftFunc(text, unicode.IsSpace)
	for _, p := range []string{"<command-name>", "<command-message>", "<command-args>", "<local-command-", "<system-reminder>", "<task-notification>", "Caveat: The messages below"} {
		if strings.HasPrefix(head, p) {
			return true
		}
	}
	return false
}

func isInterruptMarker(text string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(text, unicode.IsSpace), "[Request interrupted by user")
}

func userPromptRaw(m map[string]any) (string, bool) {
	if ty, _ := m["type"].(string); ty != "user" || flagTrue(m, "isMeta") || flagTrue(m, "isSidechain") || isCLIWrittenRow(m) {
		return "", false
	}
	if _, scheduled := transcriptread.ScheduledTask(m); scheduled {
		return "", false
	}
	msg, _ := m["message"].(map[string]any)
	raw, ok := partsText(msg["content"])
	if !ok || IsCLIEcho(raw) {
		return "", false
	}
	return raw, true
}

func IsHumanPromptRow(m map[string]any) (string, bool) {
	raw, ok := userPromptRaw(m)
	if !ok || strings.TrimSpace(raw) == "" || isInterruptMarker(raw) {
		return "", false
	}
	return pastedcontent.Original(raw), true
}

func sameOptional(a, b *string) bool {
	return a != nil && b != nil && *a == *b
}

func ParseClaudeExchanges(text string) []Exchange {
	var out []Exchange
	gap := false
	var blockMsg *string
	var blocks []string
	seenRows := map[string]bool{}
	closeLast := func() {
		for i := len(out) - 1; i >= 0; i-- {
			if out[i].Kind == "" {
				out[i].Closed = true
				return
			}
		}
	}
	for _, line := range lines(text) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		v, err := serdejson.DecodeAny(line)
		if err != nil {
			gap = true
			continue
		}
		m, ok := v.(map[string]any)
		if !ok || flagTrue(m, "isSidechain") {
			continue
		}
		ty, _ := m["type"].(string)
		switch ty {
		case "user":
			if taskID, scheduled := transcriptread.ScheduledTask(m); scheduled {
				msg, _ := m["message"].(map[string]any)
				text := strings.TrimSpace(pastedcontent.Original(strings.TrimSpace(partsTextLossy(msg["content"]))))
				if text != "" && !IsCLIEcho(text) {
					ex := Exchange{Prompt: text, Closed: true, Kind: "scheduled", ScheduledTaskID: taskID}
					if uuid, ok := m["uuid"].(string); ok && uuid != "" {
						idx := lcaux.Fingerprint(uuid)
						ex.PromptIndex = &idx
					}
					if at, ok := m["timestamp"].(string); ok {
						ex.At = &at
					}
					out = append(out, ex)
				}
				gap = true
				continue
			}
			if flagTrue(m, "isMeta") {
				continue
			}
			msg, _ := m["message"].(map[string]any)
			content, hasContent := msg["content"]
			if parts, isArr := content.([]any); isArr && slices.ContainsFunc(parts, func(p any) bool {
				pm, _ := p.(map[string]any)
				return pm["type"] == "tool_result"
			}) {
				continue
			}
			if isCLIWrittenRow(m) || (hasContent && !isTextable(content)) {
				closeLast()
				gap = true
				continue
			}
			if !hasContent {
				continue
			}
			raw, _ := partsText(content)
			if isInterruptMarker(raw) {
				gap = false
				closeLast()
				continue
			}
			original, ok := IsHumanPromptRow(m)
			if !ok {
				continue
			}
			gap = false
			closeLast()
			ex := Exchange{Prompt: strings.TrimSpace(original)}
			if uuid, ok := m["uuid"].(string); ok && uuid != "" {
				idx := lcaux.Fingerprint(uuid)
				ex.PromptIndex = &idx
			}
			if at, ok := m["timestamp"].(string); ok {
				ex.At = &at
			}
			out = append(out, ex)
		case "assistant":
			curIdx := -1
			for i := len(out) - 1; i >= 0; i-- {
				if out[i].Kind == "" {
					curIdx = i
					break
				}
			}
			if gap || curIdx < 0 {
				continue
			}
			cur := &out[curIdx]
			msg, ok := m["message"].(map[string]any)
			if !ok {
				continue
			}
			stop, isStr := msg["stop_reason"].(string)
			if !isStr || stop == "tool_use" {
				continue
			}
			reply := strings.TrimSpace(partsTextLossy(msg["content"]))
			if reply == "" {
				continue
			}
			if uuid, ok := m["uuid"].(string); ok {
				if seenRows[uuid] {
					continue
				}
				seenRows[uuid] = true
			}
			var id *string
			if s, ok := msg["id"].(string); ok {
				id = &s
			}
			if id == nil || !sameOptional(id, blockMsg) {
				blocks = nil
				blockMsg = id
			}
			if !slices.Contains(blocks, reply) {
				blocks = append(blocks, reply)
			}
			joined := strings.Join(blocks, "\n")
			cur.Reply = &joined
			cur.Closed = true
		}
	}
	return out
}

func isTextable(content any) bool {
	_, ok := partsText(content)
	return ok
}

type RuntimeSeen struct {
	Model  *string
	Effort *string
}

func ParseClaudeRuntime(text string) RuntimeSeen {
	var seen RuntimeSeen
	all := lines(text)
	for i := len(all) - 1; i >= 0; i-- {
		if seen.Model != nil && seen.Effort != nil {
			break
		}
		v, err := serdejson.DecodeAny(all[i])
		if err != nil {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if ty, _ := m["type"].(string); ty != "assistant" || flagTrue(m, "isSidechain") {
			continue
		}
		if seen.Effort == nil {
			if e, ok := m["effort"].(string); ok {
				e = strings.ToLower(strings.TrimSpace(e))
				if e != "" && isASCIIAlpha(e) {
					seen.Effort = &e
				}
			}
		}
		if seen.Model == nil {
			msg, _ := m["message"].(map[string]any)
			if s, ok := msg["model"].(string); ok {
				s = strings.TrimSpace(s)
				if strings.HasPrefix(s, "claude-") {
					seen.Model = &s
				}
			}
		}
	}
	return seen
}

func isASCIIAlpha(s string) bool {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func SameFamilyAlias(alias, id string) bool {
	baseAlias := strings.ToLower(strings.TrimSpace(strings.Split(alias, "[")[0]))
	baseID := strings.ToLower(strings.TrimSpace(strings.Split(id, "[")[0]))
	isFamily := func(a, f string) bool {
		switch a {
		case "opus", "sonnet", "haiku", "fable":
			return strings.HasPrefix(f, "claude-"+a+"-")
		}
		return false
	}
	return baseAlias == baseID || isFamily(baseAlias, baseID) || isFamily(baseID, baseAlias)
}

func splitComponents(p string) []string {
	var out []string
	for _, c := range strings.Split(p, "/") {
		if c != "" && c != "." {
			out = append(out, c)
		}
	}
	return out
}

func WithinProjects(p string, roots []string) bool {
	if transcriptread.Preserved(p) {
		return false
	}
	if !strings.HasPrefix(p, "/") || strings.ContainsFunc(p, unicode.IsControl) {
		return false
	}
	comps := splitComponents(p)
	if len(comps) == 0 || slices.Contains(comps, "..") {
		return false
	}
	name := comps[len(comps)-1]
	dot := strings.LastIndexByte(name, '.')
	if dot <= 0 || name[dot+1:] != "jsonl" {
		return false
	}
	for _, root := range roots {
		base := strings.TrimSuffix(path.Clean(root), "/")
		if rest, ok := strings.CutPrefix(path.Clean(p), base+"/projects/"); ok {
			parts := splitComponents(rest)
			if len(parts) == 2 && parts[0] != ".." && parts[1] != ".." {
				return true
			}
		}
	}
	return false
}

func recordedUnder(root, sid, recorded string) (string, bool) {
	if transcriptread.Preserved(recorded) {
		return "", false
	}
	prefix := strings.TrimRight(root, "/") + "/projects/"
	if root == "/" {
		prefix = "/projects/"
	}
	rest, ok := strings.CutPrefix(recorded, prefix)
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[0] == "." || parts[0] == ".." || parts[1] != sid+".jsonl" {
		return "", false
	}
	return recorded, true
}

func projectsDir(root string) string {
	return strings.TrimRight(root, "/") + "/projects"
}

func normalizeRoots(roots []string) []string {
	var out []string
	for _, r := range roots {
		if !strings.HasPrefix(r, "/") || slices.Contains(splitComponents(r), "..") {
			continue
		}
		out = append(out, path.Clean(r))
	}
	return out
}

func localClaudeRoots(ctx context.Context, files ports.LocalFS, roots []string) []string {
	var out []string
	for _, r := range roots {
		cur := ""
		ok := true
		for _, c := range splitComponents(r) {
			cur += "/" + c
			info, err := files.Lstat(ctx, cur)
			if err != nil || !info.IsDir() {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if info, err := files.Lstat(ctx, projectsDir(r)); err != nil || !info.IsDir() {
			continue
		}
		out = append(out, r)
	}
	return out
}

func ClaudeTail(ctx context.Context, site Site, roots []string, sid, recorded string) (string, string, bool, error) {
	if !ValidSessionID(sid) || transcriptread.Preserved(recorded) {
		return "", "", false, nil
	}
	roots = normalizeRoots(roots)
	if !site.IsLocal() {
		return claudeRemoteTail(ctx, site, roots, sid, recorded)
	}
	roots = localClaudeRoots(ctx, site.Files, roots)
	if recorded != "" {
		for _, root := range roots {
			p, ok := recordedUnder(root, sid, recorded)
			if !ok {
				continue
			}
			if !transcriptread.PathWithinRoots(ctx, site.Files, p, []string{projectsDir(root)}) {
				continue
			}
			if body, found := site.Tail(ctx, p, MaxReadBytes); found {
				return p, body, true, nil
			}
		}
		return "", "", false, nil
	}
	return claudeScanLocal(ctx, site, roots, sid)
}

func claudeRemoteTail(ctx context.Context, site Site, roots []string, sid, recorded string) (string, string, bool, error) {
	return claudeRemoteTailMax(ctx, site, roots, sid, recorded, MaxReadBytes)
}

func claudeRemoteTailMax(ctx context.Context, site Site, roots []string, sid, recorded string, max int64) (string, string, bool, error) {
	args := []string{hosts.SHQuote(claudeTailPy), hosts.SHQuote(sid), strconv.FormatInt(max, 10), hosts.SHQuote(claudeLogMark), hosts.SHQuote(recorded)}
	for _, r := range roots {
		args = append(args, hosts.SHQuote(r))
	}
	out, err := site.Shell(ctx, "python3 -I -c "+strings.Join(args, " ")+" 2>/dev/null; :")
	if err != nil {
		return "", "", false, err
	}
	p, body, ok := splitClaudeOut(out)
	return p, body, ok, nil
}

func splitClaudeOut(out string) (string, string, bool) {
	_, rest, found := strings.Cut(out, claudeLogMark+"\n")
	if !found {
		return "", "", false
	}
	return strings.Cut(rest, "\n")
}

func claudeScanLocal(ctx context.Context, site Site, roots []string, sid string) (string, string, bool, error) {
	var matches []string
	var bodies []string
	seen := map[string]bool{}
	for _, root := range roots {
		projects := root + "/projects"
		entries, err := site.Files.ReadDir(ctx, projects)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), ".") && !transcriptread.Preserved(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			dir := projects + "/" + name
			if info, err := site.Files.Lstat(ctx, dir); err != nil || !info.IsDir() {
				continue
			}
			p := dir + "/" + sid + ".jsonl"
			info, err := site.Files.Lstat(ctx, p)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if !transcriptread.PathWithinRoots(ctx, site.Files, p, []string{projectsDir(root)}) {
				continue
			}
			body, ok := site.Tail(ctx, p, MaxReadBytes)
			if !ok || seen[p] {
				continue
			}
			seen[p] = true
			matches = append(matches, p)
			bodies = append(bodies, body)
			if len(matches) > 1 {
				return "", "", false, nil
			}
		}
	}
	if len(matches) != 1 {
		return "", "", false, nil
	}
	return matches[0], bodies[0], true, nil
}
