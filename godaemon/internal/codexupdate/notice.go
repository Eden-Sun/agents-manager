package codexupdate

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const NoticePrefix = "codex 有新版"

type Prompt struct {
	From *string
	To   string
}

func cliVersionString(line string) (string, bool) {
	for _, t := range strings.Fields(line) {
		if !strings.Contains(t, ".") {
			continue
		}
		if v, ok := versionString(t); ok {
			return v, true
		}
	}
	return "", false
}

func versionsAfter(text string) (*string, string, bool) {
	var vs []string
	for _, t := range strings.FieldsFunc(text, func(c rune) bool { return (c < '0' || c > '9') && c != '.' }) {
		if !strings.Contains(t, ".") {
			continue
		}
		if v, ok := versionString(t); ok {
			vs = append(vs, v)
		}
	}
	if len(vs) >= 2 {
		return &vs[0], vs[1], true
	}
	if len(vs) == 1 {
		return nil, vs[0], true
	}
	return nil, "", false
}

func ParsePrompt(screen string) (Prompt, bool) {
	var lines []string
	for _, l := range strings.Split(screen, "\n") {
		if b := body(l); b != "" {
			lines = append(lines, b)
		}
	}
	for i, line := range lines {
		at := strings.Index(lower(line), "update available")
		if at < 0 || at > 2 || at > len(line) {
			continue
		}
		following := ""
		if i+1 < len(lines) {
			following = lines[i+1]
		}
		from, to, ok := versionsAfter(line[at:] + " " + following)
		if !ok {
			continue
		}
		next := lines[i+1:]
		if len(next) > 8 {
			next = next[:8]
		}
		menu1, menu2, boxed := false, false, false
		for n, l := range next {
			low := lower(l)
			menu1 = menu1 || strings.HasPrefix(low, "1. update now")
			menu2 = menu2 || strings.HasPrefix(low, "2. skip")
			if n < 3 && strings.Contains(low, "to update") && (strings.Contains(low, "install") || strings.Contains(low, "run ")) {
				boxed = true
			}
		}
		if (menu1 && menu2) || boxed {
			return Prompt{From: from, To: to}, true
		}
	}
	return Prompt{}, false
}

func PendingText(from *string, to string) string {
	if from != nil {
		return NoticePrefix + " " + *from + " → " + to + "，需安裝後重啟"
	}
	return NoticePrefix + " " + to + "，需安裝後重啟"
}

func isPending(notice string) bool {
	return strings.HasPrefix(notice, NoticePrefix) && strings.Contains(notice, "需安裝")
}

func PendingFrom(notice string) (string, bool) {
	if !isPending(notice) {
		return "", false
	}
	from, _, ok := versionsAfter(notice)
	if !ok || from == nil {
		return "", false
	}
	return *from, true
}

func PendingTo(notice string) (string, bool) {
	if !isPending(notice) {
		return "", false
	}
	_, to, ok := versionsAfter(notice)
	return to, ok
}

func joinVersion(v []uint64) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(parts, ".")
}

func InstalledText(disk, running string) (string, bool) {
	source := disk
	if v, ok := cliVersionString(disk); ok {
		source = v
	}
	d, ok := rstime.ParseVersion(source)
	if !ok {
		return "", false
	}
	r, ok := rstime.ParseVersion(running)
	if !ok || slices.Compare(d, r) <= 0 {
		return "", false
	}
	return NoticePrefix + " " + joinVersion(d) + "（這個 run 跑的是 " + running + "），已安裝，重啟套用", true
}

func newer(a, b string) bool {
	av, aok := rstime.ParseVersion(a)
	bv, bok := rstime.ParseVersion(b)
	if !aok {
		return false
	}
	return !bok || slices.Compare(av, bv) > 0
}

func newest(a string, b *string) string {
	if b != nil && newer(*b, a) {
		return *b
	}
	return a
}

func Decide(screenPrompt *Prompt, running, disk, upstream, existing *string) *string {
	if running == nil && existing != nil {
		if from, ok := PendingFrom(*existing); ok {
			running = &from
		}
	}
	if disk != nil && running != nil {
		if t, ok := InstalledText(*disk, *running); ok {
			return &t
		}
	}
	if disk == nil && existing != nil && strings.HasPrefix(*existing, NoticePrefix) && strings.Contains(*existing, "已安裝") {
		e := *existing
		return &e
	}
	var diskV *string
	if disk != nil {
		if v, ok := cliVersionString(*disk); ok {
			diskV = &v
		} else if v, ok := versionString(*disk); ok {
			diskV = &v
		}
	}
	have := diskV
	if have == nil && running != nil {
		if v, ok := versionString(*running); ok {
			have = &v
		}
	}
	var upstreamTarget *string
	if have != nil && upstream != nil {
		if h, ok := rstime.ParseVersion(*have); ok {
			if u, ok := versionString(*upstream); ok {
				if uv, ok := rstime.ParseVersion(u); ok && slices.Compare(uv, h) > 0 {
					upstreamTarget = &u
				}
			}
		}
	}
	if screenPrompt != nil {
		if diskV != nil {
			dv, dok := rstime.ParseVersion(*diskV)
			tv, tok := rstime.ParseVersion(screenPrompt.To)
			if dok && tok && slices.Compare(dv, tv) >= 0 {
				out := NoticePrefix + " " + screenPrompt.To + "，已安裝，重啟套用"
				if upstreamTarget != nil {
					out = PendingText(diskV, *upstreamTarget)
				}
				return &out
			}
		}
		out := PendingText(screenPrompt.From, newest(screenPrompt.To, upstreamTarget))
		return &out
	}
	if upstreamTarget != nil {
		var prevFrom, prevTo *string
		if existing != nil && isPending(*existing) {
			if from, to, ok := versionsAfter(*existing); ok {
				prevFrom, prevTo = from, &to
			}
		}
		to := newest(*upstreamTarget, prevTo)
		var from *string
		if running != nil {
			if v, ok := versionString(*running); ok {
				from = &v
			}
		}
		if from == nil {
			from = prevFrom
		}
		if from == nil {
			from = diskV
		}
		out := PendingText(from, to)
		return &out
	}
	if existing != nil && strings.HasPrefix(*existing, NoticePrefix) {
		e := *existing
		return &e
	}
	return nil
}

func RememberRunningFrom(runID, screen string, prompt *Prompt) (string, bool) {
	seen, ok := ParseRunningVersion(screen)
	if !ok && prompt != nil && prompt.From != nil {
		seen, ok = *prompt.From, true
	}
	runningVersions.Lock()
	defer runningVersions.Unlock()
	if ok {
		runningVersions.byRun[runID] = seen
		return seen, true
	}
	v, found := runningVersions.byRun[runID]
	return v, found
}
