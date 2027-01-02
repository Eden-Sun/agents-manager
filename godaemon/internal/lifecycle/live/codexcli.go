package live

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const CLIDefaultEffort = "default"

const OneshotMinVersion = "0.164.0"

const statusTailLines = 8

const (
	modelMenuTailLines       = 24
	safetyRecoursePickerTail = 20
)

type Reason string

func (r Reason) Error() string { return string(r) }

const (
	ReasonOneshotRejected     Reason = "oneshot_rejected"
	ReasonOneshotNotSupported Reason = "oneshot_not_supported"
	ReasonOneshotBecamePrompt Reason = "oneshot_became_prompt"
	ReasonOneshotUnverified   Reason = "oneshot_unverified"
	ReasonOneshotResidue      Reason = "oneshot_residue"
	ReasonOneshotNoDefault    Reason = "oneshot_no_default_effort"
	ReasonOneshotBadModel     Reason = "oneshot_bad_model"
	ReasonOneshotBadEffort    Reason = "oneshot_bad_effort"
	ReasonBusyNotReady        Reason = "busy_not_ready"
	ReasonReadbackModel       Reason = "readback_model_mismatch"
	ReasonReadbackEffort      Reason = "readback_effort_mismatch"
	ReasonReadbackFast        Reason = "readback_fast_mismatch"
)

type CodexRuntime struct {
	Model  string
	Effort string
	Fast   bool
}

type Settings struct {
	Model  string
	Effort string
	Fast   bool
}

type EffortAction int

const (
	EffortKeep EffortAction = iota
	EffortSet
	EffortClear
)

type FastPlan int

const (
	FastKeep FastPlan = iota
	FastToggle
	FastToggleThenCheck
)

type ModelResponse int

const (
	ModelChanged ModelResponse = iota
	ModelRejected
)

type modelReply struct {
	Kind ModelResponse
	Line string
}

func EffortMenuLabel(effort string) string {
	switch effort {
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra high"
	case "max":
		return "Max"
	case "ultra":
		return "Ultra"
	}
	return ""
}

func IsNestedEffort(effort string) bool {
	return effort == "max" || effort == "ultra"
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func asciiEqualFold(a, b string) bool {
	return asciiLower(a) == asciiLower(b)
}

func allASCII(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIDigit(c byte) bool { return '0' <= c && c <= '9' }

func isModelIDByte(c byte) bool {
	return isASCIIDigit(c) || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c == '-' || c == '.' || c == '_'
}

func hasAny(fields []string, names ...string) bool {
	for _, f := range fields {
		if slices.Contains(names, f) {
			return true
		}
	}
	return false
}

func contextPercent(line string) bool {
	_, rest, ok := strings.Cut(line, "Context")
	if !ok {
		return false
	}
	rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	return rest != "" && isASCIIDigit(rest[0])
}

func startsWithPath(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~")
}

func ParseStatusLine(screen string) (CodexRuntime, bool) {
	lines := composer.Lines(composer.CodexMainConversation(screen))
	tail := lines[max(len(lines)-statusTailLines, 0):]
	var out CodexRuntime
	found := false
	for i := 0; i < len(tail); {
		line := strings.TrimSpace(tail[i])
		if strings.Contains(line, "·") && i+1 < len(tail) {
			next := strings.TrimSpace(tail[i+1])
			navOrPrompt := strings.HasPrefix(next, "?") ||
				strings.HasPrefix(next, "←") ||
				strings.HasPrefix(next, "›") ||
				strings.HasPrefix(next, "•") ||
				strings.Contains(next, "for shortcuts") ||
				strings.Contains(next, "to interrupt")
			continuation := !navOrPrompt &&
				(strings.HasSuffix(line, "·") || strings.HasPrefix(next, "·") || contextPercent(next) || strings.Contains(next, "% left"))
			if continuation {
				line += " " + next
				i++
			}
		}
		i++
		if !strings.Contains(line, "·") {
			continue
		}
		head, after, ok := strings.Cut(line, "·")
		if !ok {
			continue
		}
		parts := strings.Fields(head)
		if len(parts) == 0 {
			continue
		}
		name, rest := composer.CodexFooterModel(parts)
		if strings.Count(line, "·") < 2 && !contextPercent(line) && !strings.Contains(line, "% left") &&
			!(name != parts[0] && startsWithPath(after)) {
			continue
		}
		model := asciiLower(name)
		if !strings.Contains(model, "-") || !allASCII(model, isModelIDByte) {
			continue
		}
		efforts := config.EffortsForKind("codex")
		valid := true
		for _, w := range rest {
			lw := asciiLower(w)
			if lw != "fast" && lw != "default" && !slices.Contains(efforts, lw) {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		runtime := CodexRuntime{Model: model}
		for _, w := range rest {
			if asciiLower(w) == "fast" {
				runtime.Fast = true
			}
		}
		for _, w := range rest {
			if lw := asciiLower(w); slices.Contains(efforts, lw) {
				runtime.Effort = lw
				break
			}
		}
		if runtime.Effort == "" {
			for _, w := range rest {
				if asciiLower(w) == "default" {
					runtime.Effort = CLIDefaultEffort
					break
				}
			}
		}
		out = runtime
		found = true
	}
	return out, found
}

func EffectiveEffort(seen CodexRuntime, prev string) string {
	if seen.Effort != "" {
		return seen.Effort
	}
	return prev
}

func EffortFollowFor(seen, prev string) (EffortAction, string) {
	switch {
	case seen == CLIDefaultEffort && prev != "" && prev != CLIDefaultEffort:
		return EffortClear, ""
	case seen == CLIDefaultEffort:
		return EffortKeep, ""
	case seen != "" && prev != seen:
		return EffortSet, seen
	}
	return EffortKeep, ""
}

func PlanFast(known, now, want bool) FastPlan {
	switch {
	case !known:
		return FastToggleThenCheck
	case now == want:
		return FastKeep
	}
	return FastToggle
}

func NeedsSecondToggle(known, seen, want bool) bool {
	return known && seen != want
}

func PickerNumber(screen, needle string) (int, bool) {
	if needle == "" {
		return 0, false
	}
	found, has := 0, false
	for _, raw := range composer.Lines(screen) {
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		line = strings.TrimLeft(line, "›")
		line = strings.TrimLeftFunc(line, unicode.IsSpace)
		num, rest, ok := strings.Cut(line, ".")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(num), "+"), 10, 32)
		if err != nil {
			continue
		}
		label := strings.TrimSpace(strings.Split(strings.TrimLeftFunc(rest, unicode.IsSpace), "  ")[0])
		plain, marker := label, ""
		if l, ok := strings.CutSuffix(label, " (current)"); ok {
			plain, marker = l, "(current)"
		} else if l, ok := strings.CutSuffix(label, " (default)"); ok {
			plain, marker = l, "(default)"
		}
		var matches bool
		switch needle {
		case "(current)", "(default)":
			matches = marker == needle
		default:
			matches = asciiEqualFold(plain, needle)
		}
		if matches {
			if has {
				return 0, false
			}
			found, has = int(n), true
		}
	}
	return found, has
}

func nonBlankLines(screen string) []string {
	var out []string
	for _, l := range composer.Lines(screen) {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func tailOf[T any](xs []T, n int) []T {
	return xs[max(len(xs)-n, 0):]
}

func PickerOpen(screen string, migrationPrompt func(string) bool) bool {
	return (migrationPrompt == nil || migrationPrompt(screen)) ||
		RateLimitSwitchPromptOpen(screen) ||
		SafetyRecoursePickerOpen(screen) ||
		codexupdate.UpdateMenuOpen(screen) ||
		ModelMenuOpen(screen)
}

func PickerChoiceMatches(screen, needle string, n int, migrationPrompt func(string) bool) bool {
	got, ok := PickerNumber(screen, needle)
	return PickerOpen(screen, migrationPrompt) && ok && got == n
}

func ModelMenuOpen(screen string) bool {
	raw := nonBlankLines(screen)
	lines := make([]string, len(raw))
	for i, l := range raw {
		lines[i] = strings.ToLower(strings.TrimSpace(l))
	}
	tailFrom := max(len(lines)-modelMenuTailLines, 0)
	marker := func(l string) bool {
		return strings.Contains(l, "press enter to confirm or esc to go back") ||
			strings.Contains(l, "select model and effort") ||
			strings.Contains(l, "select reasoning level")
	}
	composerRow := func(l string) bool {
		rest, ok := strings.CutPrefix(l, "›")
		if !ok {
			return false
		}
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		return !(rest != "" && isASCIIDigit(rest[0]))
	}
	menuAt, composerAt := -1, -1
	for i := len(lines) - 1; i >= 0 && menuAt < 0; i-- {
		if marker(lines[i]) {
			menuAt = i
		}
	}
	if menuAt < 0 {
		return false
	}
	for i := len(lines) - 1; i >= 0 && composerAt < 0; i-- {
		if composerRow(lines[i]) {
			composerAt = i
		}
	}
	return menuAt >= tailFrom && (composerAt < 0 || composerAt < menuAt)
}

func SafetyRecoursePickerOpen(screen string) bool {
	tailRaw := tailOf(nonBlankLines(screen), safetyRecoursePickerTail)
	lines := make([]string, len(tailRaw))
	for i, l := range tailRaw {
		lines[i] = strings.ToLower(strings.Join(strings.Fields(l), " "))
	}
	numbered := func(l string) bool {
		b := strings.TrimLeft(l, "›")
		b = strings.TrimLeftFunc(b, unicode.IsSpace)
		n, _, ok := strings.Cut(b, ". ")
		return ok && n != "" && allASCII(n, isASCIIDigit)
	}
	hasChoosing, hasFirst, numberedCount := false, false, 0
	for _, l := range lines {
		hasChoosing = hasChoosing || strings.HasPrefix(l, "choosing a rewrite sends it in a new chat")
		hasFirst = hasFirst || strings.HasPrefix(l, "› 1. ")
		if numbered(l) {
			numberedCount++
		}
	}
	return hasChoosing && hasFirst && numberedCount >= 2 && rateLimitFooterOpen(lines)
}

func TranscriptBrowserOpen(screen string) bool {
	lines := composer.Lines(screen)
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		lower := strings.ToLower(l)
		return strings.HasPrefix(lower, "browsing transcript") && strings.Contains(lower, "esc back")
	}
	return false
}

func stripANSIText(s string) string {
	lines := composer.Lines(s)
	for i, l := range lines {
		lines[i] = composer.StripANSI(l)
	}
	return strings.Join(lines, "\n")
}

func PermissionApprovalOpen(screen string) bool {
	plain := stripANSIText(composer.CodexMainConversation(screen))
	hasCommandLine := false
	for _, line := range composer.Lines(plain) {
		if strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "$ ") {
			hasCommandLine = true
			break
		}
	}
	return strings.Contains(plain, "Would you like to run the following command?") &&
		strings.Contains(plain, "Environment:") &&
		strings.Contains(plain, "Reason:") &&
		hasCommandLine &&
		strings.Contains(plain, "Yes, proceed") &&
		strings.Contains(plain, "No, and tell Codex what to do differently")
}

func OneshotSupported(runningVersion string) bool {
	running, ok := rstime.ParseVersion(runningVersion)
	if !ok {
		return false
	}
	minimum, _ := rstime.ParseVersion(OneshotMinVersion)
	return versionAtLeast(running, minimum)
}

func versionAtLeast(a, b []uint64) bool {
	for i := 0; i < min(len(a), len(b)); i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return len(a) >= len(b)
}

func oneshotTokenOK(s string) bool {
	return s != "" && allASCII(s, isModelIDByte)
}

func ConfiguredEffort(bot Settings) string {
	e := strings.TrimSpace(bot.Effort)
	if e == "" || e == CLIDefaultEffort {
		return ""
	}
	return e
}

func OneshotModelCommand(bot Settings, fields []string, defaultEffort string) (string, string, error) {
	line := "/model"
	effort := ""
	if hasAny(fields, "model", "effort") {
		if m := strings.TrimSpace(bot.Model); m != "" {
			if !oneshotTokenOK(m) {
				return "", "", ReasonOneshotBadModel
			}
			line += " " + m
		}
		configured := ConfiguredEffort(bot)
		e := configured
		if e == "" {
			e = asciiLower(defaultEffort)
			if e == "" {
				return "", "", ReasonOneshotNoDefault
			}
		}
		if EffortMenuLabel(e) == "" {
			if configured != "" {
				return "", "", ReasonOneshotBadEffort
			}
			return "", "", ReasonOneshotNoDefault
		}
		line += " --reasoning=" + e
		effort = e
	}
	if bot.Fast {
		line += " --speed=priority"
	} else {
		line += " --speed=standard"
	}
	return line, effort, nil
}

func modelResponses(screen string) []modelReply {
	var out []modelReply
	for _, raw := range composer.Lines(screen) {
		l := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(l, "• Model changed to ") && strings.HasSuffix(l, "for this session only"):
			out = append(out, modelReply{Kind: ModelChanged, Line: l})
		case strings.HasPrefix(l, "■") && (strings.Contains(l, "is unavailable") || strings.Contains(l, "Unexpected argument")):
			out = append(out, modelReply{Kind: ModelRejected, Line: l})
		}
	}
	return out
}

func lastReply(rs []modelReply) (modelReply, bool) {
	if len(rs) == 0 {
		return modelReply{}, false
	}
	return rs[len(rs)-1], true
}

func newModelResponse(before, after []modelReply) (ModelResponse, bool) {
	b, bok := lastReply(before)
	a, aok := lastReply(after)
	grew := len(after) != len(before) || bok != aok || a != b
	if !grew || !aok {
		return 0, false
	}
	return a.Kind, true
}

func HasNewNonblankLine(before, after string) bool {
	seen := map[string]int{}
	for _, l := range composer.Lines(before) {
		if t := strings.TrimSpace(l); t != "" {
			seen[t]++
		}
	}
	for _, l := range composer.Lines(after) {
		if t := strings.TrimSpace(l); t != "" {
			seen[t]--
			if seen[t] < 0 {
				return true
			}
		}
	}
	return false
}

func BusyFastBlocked(plain, styled string, migrationPrompt func(string) bool) bool {
	return PickerOpen(plain, migrationPrompt) || composer.BoxStateFor("codex", styled) != composer.BoxEmpty
}

func Verify(seen CodexRuntime, bot Settings, fields []string) error {
	if m := strings.TrimSpace(bot.Model); m != "" && !asciiEqualFold(seen.Model, m) {
		return ReasonReadbackModel
	}
	if e := ConfiguredEffort(bot); e != "" && seen.Effort != e {
		return ReasonReadbackEffort
	}
	if slices.Contains(fields, "fast") && seen.Fast != bot.Fast {
		return ReasonReadbackFast
	}
	return nil
}
