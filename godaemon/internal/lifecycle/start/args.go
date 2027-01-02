package start

import (
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	GrokResumeLatest = "-1"
	grokProbeMark    = "---AM-GROK-SESSIONS---"
)

var grokResumeLatestSince = []uint64{1, 0, 97}

func codexResumeCwdArgs(botArgs []string, cwd string) []string {
	for _, a := range botArgs {
		if a == "-C" || a == "--cd" || strings.HasPrefix(a, "--cd=") {
			return nil
		}
	}
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	return []string{"-C", cwd}
}

func validateGrokLaunchArgs(kind string, args []string) error {
	if kind != "grok" {
		return nil
	}
	seen := map[string]bool{}
	for _, arg := range args {
		if arg == "--" {
			break
		}
		flag := arg
		if i := strings.IndexByte(arg, '='); i >= 0 {
			flag = arg[:i]
		}
		var canonical string
		switch flag {
		case "--always-approve", "--permission-mode", "--sandbox", "--rules", "--model",
			"--resume", "--fork-session", "--tools", "--disallowed-tools":
			canonical = flag
		default:
			short, ok := strings.CutPrefix(flag, "-")
			if !ok {
				continue
			}
			short = strings.TrimLeft(short, "c")
			if short == "" {
				continue
			}
			switch []rune(short)[0] {
			case 'm':
				canonical = "--model"
			case 'r':
				canonical = "--resume"
			default:
				continue
			}
		}
		if seen[canonical] {
			return &ports.LcError{Kind: ports.LcBad, Message: "Grok 啟動參數重複：" + canonical}
		}
		seen[canonical] = true
	}
	return nil
}

func codexPaneGuardArgs(kind string) []string {
	if kind != "codex" {
		return nil
	}
	return []string{"--no-daemon", "--no-alt-screen", "-c", "tui.show_tooltips=false", "-c", "allow_login_shell=false"}
}

func resumeArgsByKind(kind, sessionID string) ([]string, string) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, "no_session_id"
	}
	switch kinds.Harness(kind) {
	case "claude", "grok":
		return []string{"--resume", sessionID}, ""
	case "codex", muse.Kind:
		return []string{"resume", sessionID}, ""
	case "agy":
		if transcript.AgyValidSessionID(strings.TrimSpace(sessionID)) {
			return []string{"--conversation=" + strings.TrimSpace(sessionID)}, ""
		}
		return nil, "no_session_id"
	default:
		return nil, "unsupported_kind"
	}
}

func ForkArgsByKind(kind, sessionID string) ([]string, string) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, "no_session_id"
	}
	switch kinds.Harness(kind) {
	case "claude", "grok":
		return []string{"--resume", sessionID, "--fork-session"}, ""
	case "codex":
		return []string{"fork", sessionID}, ""
	default:
		return nil, "unsupported_kind"
	}
}

type GrokLatestFacts struct {
	Version            *string
	HadConversation    bool
	OtherGrokBotsInCwd int64
	SessionsInCwd      int64
}

func GrokResumeLatestAllowed(f GrokLatestFacts) bool {
	if !f.HadConversation || f.OtherGrokBotsInCwd != 0 || f.SessionsInCwd <= 0 || f.Version == nil {
		return false
	}
	v, ok := rstime.ParseVersion(*f.Version)
	return ok && compareVersions(v, grokResumeLatestSince) >= 0
}

func compareVersions(a, b []uint64) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}

func GrokSessionDirKey(cwd string) (string, bool) {
	if len(cwd) > 1 {
		cwd = strings.TrimRight(cwd, "/")
	}
	if !strings.HasPrefix(cwd, "/") {
		return "", false
	}
	for i := 0; i < len(cwd); i++ {
		b := cwd[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '/' || b == '.' || b == '-') {
			return "", false
		}
	}
	return strings.ReplaceAll(cwd, "/", "%2F"), true
}

func cliVersionString(line string) (string, bool) {
	for _, tok := range strings.Fields(line) {
		if !strings.Contains(tok, ".") {
			continue
		}
		parts, ok := rstime.ParseVersion(tok)
		if !ok || len(parts) == 0 {
			continue
		}
		out := make([]string, len(parts))
		for i, n := range parts {
			out[i] = fmt.Sprint(n)
		}
		return strings.Join(out, "."), true
	}
	return "", false
}

func ParseGrokProbe(out string) (*string, int64) {
	head, tail, _ := strings.Cut(out, grokProbeMark)
	var version *string
	for _, line := range rustLines(head) {
		if v, ok := cliVersionString(line); ok {
			version = &v
			break
		}
	}
	var n int64
	for _, line := range rustLines(tail) {
		if strings.TrimSpace(line) == "S" {
			n++
		}
	}
	return version, n
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func hasProfileArg(args ...[]string) bool {
	for _, list := range args {
		for _, a := range list {
			if a == "-p" || a == "--profile" || strings.HasPrefix(a, "--profile=") {
				return true
			}
		}
	}
	return false
}

func claudeExcludeDynamicArgs(args []string) []string {
	for _, a := range args {
		if a == "--exclude-dynamic-system-prompt-sections" {
			return nil
		}
	}
	return []string{"--exclude-dynamic-system-prompt-sections"}
}

func claudeForkPromptArgs(args []string) []string {
	for _, a := range args {
		if a == "--system-prompt-snapshot" || strings.HasPrefix(a, "--system-prompt-snapshot=") {
			return nil
		}
	}
	return []string{"--system-prompt-snapshot", "off"}
}

var claudeSessionConflicts = []string{"--resume", "-r", "--continue", "-c", "--session-id", "--from-pr", "--fork-session"}

func claudeFreshSessionID(args []string) (string, bool) {
	for _, a := range args {
		for _, c := range claudeSessionConflicts {
			if a == c || strings.HasPrefix(a, c+"=") {
				return "", false
			}
		}
	}
	id := db.NewULID()
	raw, err := ulidBytes(id)
	if err != nil {
		return "", false
	}
	raw[6] = raw[6]&0x0f | 0x70
	raw[8] = raw[8]&0x3f | 0x80
	h := hex.EncodeToString(raw[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], true
}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func ulidBytes(s string) ([16]byte, error) {
	var out [16]byte
	if len(s) != 26 {
		return out, fmt.Errorf("ulid %q has %d characters", s, len(s))
	}
	var hi, lo uint64
	for i := 0; i < 26; i++ {
		v := strings.IndexByte(crockford, s[i])
		if v < 0 {
			return out, fmt.Errorf("ulid %q has a non-Crockford character", s)
		}
		hi = hi<<5 | lo>>59
		lo = lo<<5 | uint64(v)
	}
	for i := 0; i < 8; i++ {
		out[i] = byte(hi >> (56 - 8*i))
		out[8+i] = byte(lo >> (56 - 8*i))
	}
	return out, nil
}

func applyAgySendNow(args []string) ([]string, bool) {
	i := -1
	for j, a := range args {
		if a == "--settings" || strings.HasPrefix(a, "--settings=") {
			i = j
			break
		}
	}
	if i < 0 {
		return append(args, "--settings", `{"queuedMessages":"send-immediately"}`), true
	}
	slot, raw := i, ""
	if inline, ok := strings.CutPrefix(args[i], "--settings="); ok {
		raw = inline
	} else if i+1 < len(args) {
		slot, raw = i+1, args[i+1]
	} else {
		return args, false
	}
	value, err := serdejson.DecodeAny(raw)
	if err != nil {
		return args, false
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return args, false
	}
	obj["queuedMessages"] = "send-immediately"
	merged, err := serdejson.Marshal(obj)
	if err != nil {
		return args, false
	}
	if slot == i {
		args[i] = "--settings=" + string(merged)
	} else {
		args[slot] = string(merged)
	}
	return args, true
}

var codexAutoReviewDefaultSince = []uint64{0, 180, 0}

func codexVersionAtLeast(versionOutput string, minimum []uint64) bool {
	for _, tok := range strings.Fields(versionOutput) {
		if !strings.Contains(tok, ".") {
			continue
		}
		release, _, _ := strings.Cut(tok, "-")
		if v, ok := rstime.ParseVersion(release); ok && len(v) > 0 {
			return compareVersions(v, minimum) >= 0
		}
	}
	return false
}

func codexReviewerPinArgs(bot db.Bot, args []string, versionOutput string) []string {
	if bot.Kind != "codex" || bot.AutoApprove != 0 || !codexVersionAtLeast(versionOutput, codexAutoReviewDefaultSince) {
		return nil
	}
	for _, a := range args {
		switch {
		case a == "--approve-for-me", a == "--yolo", a == "--dangerously-bypass-approvals-and-sandbox",
			strings.Contains(a, "approvals_reviewer"):
			return nil
		}
	}
	return []string{"-c", `approvals_reviewer="user"`}
}

func codexInstantInterruptArgs(flagOn, restricted bool) []string {
	if flagOn && !restricted {
		return []string{"-c", "features.instant_interrupt=true", "-c", "suppress_unstable_features_warning=true"}
	}
	return nil
}

func addDirArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--add-dir" {
			if i+1 < len(args) {
				i++
				if d := args[i]; d != "" && !strings.HasPrefix(d, "--") {
					out = append(out, d)
				}
			}
		} else if d, ok := strings.CutPrefix(a, "--add-dir="); ok && d != "" {
			out = append(out, d)
		}
	}
	return out
}

func claudeAccountFileDir(identityEnv map[string]string, home string, expand func(value, home string) string) string {
	if d := strings.TrimSpace(identityEnv["CLAUDE_CONFIG_DIR"]); d != "" {
		return expand(d, home)
	}
	return home
}

func BotCwd(bot db.Bot, project db.Project) string {
	if bot.Cwd != nil {
		if c := strings.TrimSpace(*bot.Cwd); c != "" {
			return c
		}
	}
	return project.Path
}

func TabLabel(bot db.Bot) string {
	if n := strings.TrimSpace(bot.Name); n != "" {
		return n
	}
	return "bot"
}

func botArgs(bot db.Bot) []string {
	value, err := serdejson.DecodeAny(bot.ArgsJSON)
	if err != nil {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}
