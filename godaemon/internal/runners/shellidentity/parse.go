package shellidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	msgUnverified  = "The shell startup source could not be verified."
	msgUnsupported = "The startup file contains syntax outside the supported static settings and single-line alias subset."
)

type Ref struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type workerFile struct {
	Text    *string `json:"text"`
	Symlink bool    `json:"symlink"`
	Regular bool    `json:"regular"`
	Mode    uint32  `json:"mode"`
	UID     uint32  `json:"uid"`
	Nlink   uint64  `json:"nlink"`
}

type snapshot struct {
	Home    string
	Shell   string
	HomeUID uint32
	Files   map[string]*workerFile
}

type candidate struct {
	Profile     string
	Original    string
	Replacement string
}

func conflict(host, identity, reason, message string, backup *string, refs []Ref, restored *bool) *ports.LcError {
	extra := map[string]any{"host": host, "kind": "claude", "identity": identity, "message": message}
	if backup != nil {
		extra["backup_path"] = *backup
	}
	if refs != nil {
		extra["refs"] = refs
	}
	if restored != nil {
		extra["restored"] = *restored
	}
	return ports.NewLcConflict(reason, extra)
}

func plain(host, identity, reason, message string) *ports.LcError {
	return conflict(host, identity, reason, message, nil, nil, nil)
}

func unsupported(host, identity string) *ports.LcError {
	return plain(host, identity, "alias_definition_unsupported", msgUnsupported)
}

func workerReason(reason string) (string, string) {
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
	default:
		return "alias_source_unknown", "The shell startup source could not be verified safely."
	}
}

func workerError(host, identity, reason string, backup *string) *ports.LcError {
	code, message := workerReason(reason)
	return conflict(host, identity, code, message, backup, nil, nil)
}

func safeMeta(f *workerFile, homeUID uint32) bool {
	return !f.Symlink && f.Regular && f.UID == homeUID && f.Nlink == 1 && f.Mode&0o7022 == 0
}

func explicitlyReferences(kind string, botIdentity *string, identity string) bool {
	return kind == "claude" && botIdentity != nil && *botIdentity == identity
}

func requiredFile(s *snapshot, key, host, identity string) (*workerFile, *ports.LcError) {
	if f := s.Files[key]; f != nil {
		return f, nil
	}
	return nil, plain(host, identity, "alias_source_unknown", msgUnverified)
}

func isCommentOrBlank(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

type rawLine struct {
	raw, line string
}

func normalizedLines(text string) []rawLine {
	var out []rawLine
	for _, raw := range strings.SplitAfter(text, "\n") {
		if raw == "" {
			continue
		}
		line := strings.TrimSuffix(raw, "\n")
		line = strings.TrimSuffix(line, "\r")
		out = append(out, rawLine{raw: raw, line: line})
	}
	return out
}

func outputLines(text string) []string {
	var out []string
	for _, raw := range strings.SplitAfter(text, "\n") {
		if raw == "" {
			continue
		}
		if line, ended := strings.CutSuffix(raw, "\n"); ended {
			raw = strings.TrimSuffix(line, "\r")
		}
		out = append(out, raw)
	}
	return out
}

func withoutShellComment(line string) string {
	var quote rune
	previousWhitespace := true
	for index, ch := range line {
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '#' && previousWhitespace:
			return strings.TrimRightFunc(line[:index], unicode.IsSpace)
		}
		previousWhitespace = unicode.IsSpace(ch)
	}
	return line
}

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func allBytes(s, extra string) bool {
	for i := 0; i < len(s); i++ {
		if !isAlnum(s[i]) && strings.IndexByte(extra, s[i]) < 0 {
			return false
		}
	}
	return true
}

func quoted(s string, q byte) (string, bool) {
	if len(s) < 2 || s[0] != q || s[len(s)-1] != q {
		return "", false
	}
	return s[1 : len(s)-1], true
}

func directAliasLine(line string) (name, body string, quote byte, ok bool) {
	line = strings.TrimSpace(withoutShellComment(line))
	statement, found := strings.CutPrefix(line, "alias ")
	if !found {
		return "", "", 0, false
	}
	name, rest, found := strings.Cut(statement, "=")
	if !found || name == "" {
		return "", "", 0, false
	}
	if c := name[0]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') && c != '_' {
		return "", "", 0, false
	}
	if !allBytes(name, "_") {
		return "", "", 0, false
	}
	if b, single := quoted(rest, '\''); single {
		body, quote = b, '\''
	} else if b, double := quoted(rest, '"'); double {
		body, quote = b, '"'
	} else {
		return "", "", 0, false
	}
	if strings.ContainsAny(body, "'`") || strings.Contains(body, "$(") || !allBytes(body, " \t$#._/-=:+,@%*?!~") {
		return "", "", 0, false
	}
	return name, body, quote, true
}

func stripVars(s string) string {
	for _, v := range []string{"${HOME}", "${PATH}", "$HOME", "$PATH"} {
		s = strings.ReplaceAll(s, v, "")
	}
	return s
}

func safeSettingLine(line string) bool {
	line = strings.TrimSpace(withoutShellComment(line))
	assignment := strings.TrimPrefix(line, "export ")
	key, value, found := strings.Cut(assignment, "=")
	if !found {
		return false
	}
	localeKey := false
	if tail, isLC := strings.CutPrefix(key, "LC_"); isLC && tail != "" {
		localeKey = true
		for i := 0; i < len(tail); i++ {
			c := tail[i]
			if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
				localeKey = false
			}
		}
	}
	if key != "PATH" && key != "PS1" && key != "LANG" && key != "TERM" && !localeKey {
		return false
	}
	if inner, single := quoted(value, '\''); single {
		return !strings.ContainsAny(inner, "'\n")
	}
	if inner, double := quoted(value, '"'); double {
		if strings.Contains(stripVars(inner), "$") {
			return false
		}
		return allBytes(inner, " $._/:+~-") && !strings.Contains(inner, "$(") && !strings.ContainsAny(inner, "`;")
	}
	rest := stripVars(value)
	return !strings.Contains(rest, "$") && allBytes(rest, "_./:+~-")
}

func probeAliasLine(line, wanted string) (string, bool) {
	line = strings.TrimPrefix(line, "alias ")
	value, found := strings.CutPrefix(line, wanted+"=")
	if !found {
		return "", false
	}
	body := value
	if inner, single := quoted(value, '\''); single {
		body = inner
	}
	if body == "" || strings.Contains(body, "'") || !validAliasBody(body) {
		return "", false
	}
	return body, true
}

func asciiFields(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
	})
}

func validAliasBody(body string) bool {
	words := asciiFields(body)
	if len(words) == 0 {
		return false
	}
	commandAt := 0
	if value, found := strings.CutPrefix(words[0], "CLAUDE_CONFIG_DIR="); found {
		homeOK := !strings.Contains(value, "$") || value == "$HOME" || (strings.HasPrefix(value, "$HOME/") && !strings.Contains(value[6:], "$"))
		if value == "" || !allBytes(value, "$HOME/._-") || !homeOK {
			return false
		}
		commandAt = 1
	}
	if commandAt >= len(words) {
		return false
	}
	command := words[commandAt]
	if command[strings.LastIndexByte(command, '/')+1:] != "claude" {
		return false
	}
	for _, word := range words[commandAt:] {
		if word == "" || !allBytes(word, "._/-=+") {
			return false
		}
	}
	return true
}

func profileUsesBashrc(text, host, identity string) *ports.LcError {
	sources, inGuard := 0, false
	for _, l := range normalizedLines(text) {
		if isCommentOrBlank(l.line) {
			continue
		}
		line := strings.TrimSpace(withoutShellComment(l.line))
		switch {
		case line == `. "$HOME/.bashrc"` || line == `source "$HOME/.bashrc"` || line == ". ~/.bashrc" || line == "source ~/.bashrc":
			sources++
		case !inGuard && (line == `if [ -f "$HOME/.bashrc" ]; then` || line == "if [ -f ~/.bashrc ]; then"):
			inGuard = true
		case inGuard && line == "fi":
			inGuard = false
		case safeSettingLine(line) && !inGuard:
		default:
			return unsupported(host, identity)
		}
	}
	if sources == 1 && !inGuard {
		return nil
	}
	return plain(host, identity, "alias_source_unknown", "The login shell does not have one verifiable direct .bashrc source.")
}

func onlyComments(text, host, identity string) *ports.LcError {
	for _, l := range normalizedLines(text) {
		if !isCommentOrBlank(l.line) {
			return unsupported(host, identity)
		}
	}
	return nil
}

func shellName(shell string) string {
	trimmed := strings.TrimRight(shell, "/")
	name := trimmed[strings.LastIndexByte(trimmed, '/')+1:]
	if name == "." || name == ".." {
		return ""
	}
	return name
}

func sourceCandidate(s *snapshot, name, probe, host string) (*candidate, *ports.LcError) {
	if !strings.HasPrefix(s.Shell, "/") {
		return nil, plain(host, name, "alias_source_unknown", "The host did not report an absolute login-shell path.")
	}
	var profile string
	var target *workerFile
	switch shellName(s.Shell) {
	case "bash":
		selected := ""
		for _, key := range []string{"bash_profile", "bash_login", "profile"} {
			if s.Files[key] != nil {
				selected = key
				break
			}
		}
		if selected == "" {
			return nil, plain(host, name, "alias_source_unknown", "The login shell has no verifiable startup file.")
		}
		startup := s.Files[selected]
		if !safeMeta(startup, s.HomeUID) {
			return nil, plain(host, name, "alias_source_unknown", "A login startup file has unsafe ownership or permissions.")
		}
		if startup.Text == nil {
			return nil, unsupported(host, name)
		}
		if err := profileUsesBashrc(*startup.Text, host, name); err != nil {
			return nil, err
		}
		if s.Files["bash_aliases"] != nil {
			return nil, plain(host, name, "alias_source_unknown", "A separate .bash_aliases source makes this alias origin ambiguous.")
		}
		f, err := requiredFile(s, "bashrc", host, name)
		if err != nil {
			return nil, err
		}
		profile, target = "bashrc", f
	case "zsh":
		for _, key := range []string{"zshenv", "zprofile", "zlogin"} {
			f := s.Files[key]
			if f == nil {
				continue
			}
			if !safeMeta(f, s.HomeUID) {
				return nil, plain(host, name, "alias_source_unknown", "A login startup file has unsafe ownership or permissions.")
			}
			if f.Text == nil {
				return nil, unsupported(host, name)
			}
			if err := onlyComments(*f.Text, host, name); err != nil {
				return nil, err
			}
		}
		f, err := requiredFile(s, "zshrc", host, name)
		if err != nil {
			return nil, err
		}
		profile, target = "zshrc", f
	default:
		return nil, plain(host, name, "alias_source_unknown", "Only bash and zsh startup sources are supported.")
	}
	if !safeMeta(target, s.HomeUID) {
		return nil, plain(host, name, "alias_source_unknown", "The candidate startup file has unsafe ownership or permissions.")
	}
	if target.Text == nil {
		return nil, unsupported(host, name)
	}
	original := *target.Text
	lines := normalizedLines(original)
	type match struct {
		index int
		body  string
	}
	var matches []match
	for index, l := range lines {
		if isCommentOrBlank(l.line) {
			continue
		}
		if defined, body, quote, ok := directAliasLine(l.line); ok {
			if defined == name && (quote != '\'' || !validAliasBody(body)) {
				return nil, unsupported(host, name)
			}
			if defined == name {
				matches = append(matches, match{index: index, body: body})
			}
		} else if !safeSettingLine(l.line) {
			return nil, unsupported(host, name)
		}
	}
	if len(matches) == 0 {
		return nil, plain(host, name, "alias_source_unknown", "No direct definition was found in the supported startup file.")
	}
	if len(matches) != 1 {
		return nil, plain(host, name, "alias_definition_duplicate", "More than one direct definition matches this alias.")
	}
	active, found, err := parseProbe(probe, name, host)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, plain(host, name, "alias_source_unknown", "The login shell did not report the expected alias.")
	}
	if active != matches[0].body {
		return nil, plain(host, name, "identity_source_mismatch", "The active shell alias does not match its startup-file definition.")
	}
	start := 0
	for _, l := range lines[:matches[0].index] {
		start += len(l.raw)
	}
	end := start + len(lines[matches[0].index].raw)
	return &candidate{Profile: profile, Original: original, Replacement: original[:start] + original[end:]}, nil
}

func parseProbe(output, name, host string) (string, bool, *ports.LcError) {
	body, found := "", false
	for _, line := range outputLines(output) {
		if !strings.HasPrefix(line, "alias "+name+"=") && !strings.HasPrefix(line, name+"=") {
			continue
		}
		parsed, ok := probeAliasLine(line, name)
		if !ok || !validAliasBody(parsed) {
			return "", false, unsupported(host, name)
		}
		if found {
			return "", false, plain(host, name, "alias_definition_duplicate", "The login shell reported duplicate alias definitions.")
		}
		body, found = parsed, true
	}
	return body, found, nil
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
