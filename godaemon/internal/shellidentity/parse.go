package shellidentity

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const ProbeSentinel = "__AGM_CC_ALIAS_PROBE_OK__"

type IdentityRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type WorkerFile struct {
	Text    *string `json:"text"`
	Symlink bool    `json:"symlink"`
	Regular bool    `json:"regular"`
	Mode    uint32  `json:"mode"`
	UID     uint32  `json:"uid"`
	Nlink   uint64  `json:"nlink"`
}

type Snapshot struct {
	Home    string
	Shell   string
	HomeUID uint32
	Files   map[string]*WorkerFile
}

type WorkerReply struct {
	OK              bool                   `json:"ok"`
	Reason          *string                `json:"reason"`
	Home            *string                `json:"home"`
	Shell           *string                `json:"shell"`
	HomeUID         *uint32                `json:"home_uid"`
	Files           map[string]*WorkerFile `json:"files"`
	BackupPath      *string                `json:"backup_path"`
	CandidateSHA256 *string                `json:"candidate_sha256"`
	Replaced        bool                   `json:"replaced"`
}

func Conflict(host, identity, reason, message string, backupPath *string, refs []IdentityRef, restored *bool) *ports.LcError {
	extra := map[string]any{"host": host, "kind": "claude", "identity": identity, "message": message}
	if backupPath != nil {
		extra["backup_path"] = *backupPath
	}
	if refs != nil {
		extra["refs"] = refs
	}
	if restored != nil {
		extra["restored"] = *restored
	}
	return ports.NewLcConflict(reason, extra)
}

func InvalidIdentity(host, identity, message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
		"error": "bad_request", "reason": "invalid_shell_identity", "message": message,
		"host": host, "kind": "claude", "identity": identity,
	}}
}

func sourceUnknown(host, identity string) *ports.LcError {
	return Conflict(host, identity, "alias_source_unknown", "The shell startup source could not be verified.", nil, nil, nil)
}

func (r WorkerReply) Snapshot(host, identity string) (Snapshot, *ports.LcError) {
	if !r.OK {
		reason := "source_unknown"
		if r.Reason != nil {
			reason = *r.Reason
		}
		return Snapshot{}, WorkerError(host, identity, reason, r.BackupPath)
	}
	if r.Home == nil || r.Shell == nil || r.HomeUID == nil || r.Files == nil {
		return Snapshot{}, sourceUnknown(host, identity)
	}
	return Snapshot{Home: *r.Home, Shell: *r.Shell, HomeUID: *r.HomeUID, Files: r.Files}, nil
}

func WorkerReason(reason string) (string, string) {
	switch reason {
	case "source_unknown", "unsupported_shell", "source_unsupported", "unsafe_file", "host_home_changed":
		return "alias_source_unknown", "The shell startup source could not be verified safely."
	case "unsupported_zdotdir":
		return "alias_source_unknown", "ZDOTDIR differs from HOME, so the zsh startup source cannot be verified safely."
	case "alias_missing":
		return "alias_source_unknown", "The alias is no longer present in the verified startup source."
	case "alias_duplicate":
		return "alias_definition_duplicate", "More than one direct definition matches this alias."
	case "alias_value_mismatch":
		return "identity_source_mismatch", "The active shell alias does not match its startup-file definition."
	case "file_changed":
		return "alias_file_changed", "The startup file changed while removal was being prepared."
	case "backup_failed":
		return "alias_backup_failed", "A private retained backup could not be created."
	case "backup_mismatch":
		return "alias_backup_mismatch", "The retained backup no longer matches the startup file snapshot."
	case "candidate_changed":
		return "alias_candidate_changed", "The prepared replacement candidate changed before commit."
	case "syntax_check_failed":
		return "alias_syntax_check_failed", "The candidate startup file did not pass the shell syntax check."
	case "commit_failed":
		return "alias_write_failed", "The startup file could not be safely replaced."
	case "probe_failed":
		return "alias_probe_failed", "The login shell could not verify the alias after replacement."
	case "alias_still_defined":
		return "alias_still_defined", "The login shell still reports this alias after replacement."
	case "restore_conflict", "restore_failed":
		return "alias_restore_conflict", "The original startup file could not be conditionally restored safely."
	}
	return "alias_source_unknown", "The shell startup source could not be verified safely."
}

func WorkerError(host, identity, reason string, backupPath *string) *ports.LcError {
	code, message := WorkerReason(reason)
	return Conflict(host, identity, code, message, backupPath, nil, nil)
}

func SafeMeta(f *WorkerFile, homeUID uint32) bool {
	return !f.Symlink && f.Regular && f.UID == homeUID && f.Nlink == 1 && f.Mode&0o7022 == 0
}

func ExplicitlyReferences(kind string, botIdentity *string, identity string) bool {
	return kind == "claude" && botIdentity != nil && *botIdentity == identity
}

func RequiredFile(s Snapshot, key, host, identity string) (*WorkerFile, *ports.LcError) {
	f := s.Files[key]
	if f == nil {
		return nil, sourceUnknown(host, identity)
	}
	return f, nil
}

func Unsupported(host, identity string) *ports.LcError {
	return Conflict(host, identity, "alias_definition_unsupported", "The startup file contains syntax outside the supported static settings and single-line alias subset.", nil, nil, nil)
}

func IsCommentOrBlank(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

type NormLine struct {
	Index int
	Raw   string
	Line  string
}

func NormalizedLines(text string) []NormLine {
	var out []NormLine
	i := 0
	for len(text) > 0 {
		n := strings.IndexByte(text, '\n')
		var raw string
		if n < 0 {
			raw, text = text, ""
		} else {
			raw, text = text[:n+1], text[n+1:]
		}
		line := strings.TrimSuffix(raw, "\n")
		line = strings.TrimSuffix(line, "\r")
		out = append(out, NormLine{Index: i, Raw: raw, Line: line})
		i++
	}
	return out
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == 0x85 || r == 0xA0 || (r > 0xFF && strings.ContainsRune("                　", r))
}

func WithoutShellComment(line string) string {
	var quote rune
	prevWS := true
	for i, ch := range line {
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
		} else if ch == '\'' || ch == '"' {
			quote = ch
		} else if ch == '#' && prevWS {
			return strings.TrimRightFunc(line[:i], isSpace)
		}
		prevWS = isSpace(ch)
	}
	return line
}

func trim(s string) string { return strings.TrimFunc(s, isSpace) }

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func alnumOr(extra string) func(byte) bool {
	return func(b byte) bool { return isAlnum(b) || strings.IndexByte(extra, b) >= 0 }
}

func stripQuoted(s string, q byte) (string, bool) {
	if len(s) >= 1 && s[0] == q {
		rest := s[1:]
		if len(rest) >= 1 && rest[len(rest)-1] == q {
			return rest[:len(rest)-1], true
		}
	}
	return "", false
}

type AliasDef struct {
	Name  string
	Body  string
	Quote byte
}

func DirectAliasLine(line string) (AliasDef, bool) {
	line = trim(WithoutShellComment(line))
	stmt, ok := strings.CutPrefix(line, "alias ")
	if !ok {
		return AliasDef{}, false
	}
	name, rest, ok := strings.Cut(stmt, "=")
	if !ok {
		return AliasDef{}, false
	}
	if name == "" || !(name[0] >= 'a' && name[0] <= 'z' || name[0] >= 'A' && name[0] <= 'Z') && name[0] != '_' {
		return AliasDef{}, false
	}
	if !allBytes(name, alnumOr("_")) {
		return AliasDef{}, false
	}
	var body string
	var quote byte
	if b, ok := stripQuoted(rest, '\''); ok {
		body, quote = b, '\''
	} else if b, ok := stripQuoted(rest, '"'); ok {
		body, quote = b, '"'
	} else {
		return AliasDef{}, false
	}
	if strings.Contains(body, "'") || strings.Contains(body, "`") || strings.Contains(body, "$(") ||
		!allBytes(body, alnumOr(" \t$#._/-=:+,@%*?!~")) {
		return AliasDef{}, false
	}
	return AliasDef{Name: name, Body: body, Quote: quote}, true
}

func stripVars(s string) string {
	for _, v := range []string{"${HOME}", "${PATH}", "$HOME", "$PATH"} {
		s = strings.ReplaceAll(s, v, "")
	}
	return s
}

func SafeSettingLine(line string) bool {
	line = trim(WithoutShellComment(line))
	assignment := strings.TrimPrefix(line, "export ")
	key, value, ok := strings.Cut(assignment, "=")
	if !ok {
		return false
	}
	localeKey := false
	if tail, ok := strings.CutPrefix(key, "LC_"); ok {
		localeKey = tail != "" && allBytes(tail, func(b byte) bool { return b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' })
	}
	switch key {
	case "PATH", "PS1", "LANG", "TERM":
	default:
		if !localeKey {
			return false
		}
	}
	if inner, ok := stripQuoted(value, '\''); ok {
		return !strings.Contains(inner, "'") && !strings.Contains(inner, "\n")
	}
	if inner, ok := stripQuoted(value, '"'); ok {
		if strings.Contains(stripVars(inner), "$") {
			return false
		}
		return allBytes(inner, alnumOr(" $._/:+~-")) && !strings.Contains(inner, "$(") && !strings.Contains(inner, "`") && !strings.Contains(inner, ";")
	}
	wv := stripVars(value)
	return !strings.Contains(wv, "$") && allBytes(wv, alnumOr("_./:+~-"))
}

func ProbeAliasLine(line, wanted string) (string, bool) {
	line = strings.TrimPrefix(line, "alias ")
	value, ok := strings.CutPrefix(line, wanted+"=")
	if !ok {
		return "", false
	}
	body := value
	if b, ok := stripQuoted(value, '\''); ok {
		body = b
	}
	if body != "" && !strings.Contains(body, "'") && ValidAliasBody(body) {
		return body, true
	}
	return "", false
}

func ValidAliasBody(body string) bool {
	words := strings.Fields(body)
	if len(words) == 0 {
		return false
	}
	at := 0
	if value, ok := strings.CutPrefix(words[0], "CLAUDE_CONFIG_DIR="); ok {
		homeOK := !strings.Contains(value, "$") || value == "$HOME" || (strings.HasPrefix(value, "$HOME/") && !strings.Contains(value[6:], "$"))
		if value == "" || !allBytes(value, alnumOr("$HOME/._-")) || !homeOK {
			return false
		}
		at = 1
	}
	if at >= len(words) {
		return false
	}
	w := words[at]
	if i := strings.LastIndexByte(w, '/'); i >= 0 {
		w = w[i+1:]
	}
	if w != "claude" {
		return false
	}
	for _, word := range words[at:] {
		if word == "" || !allBytes(word, alnumOr("._/-=+")) {
			return false
		}
	}
	return true
}
