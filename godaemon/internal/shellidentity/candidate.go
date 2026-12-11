package shellidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func ProfileUsesBashrc(text, host, identity string) *ports.LcError {
	sources := 0
	inGuard := false
	for _, l := range NormalizedLines(text) {
		if IsCommentOrBlank(l.Line) {
			continue
		}
		line := trim(WithoutShellComment(l.Line))
		switch {
		case line == ". \"$HOME/.bashrc\"" || line == "source \"$HOME/.bashrc\"" || line == ". ~/.bashrc" || line == "source ~/.bashrc":
			sources++
		case !inGuard && (line == "if [ -f \"$HOME/.bashrc\" ]; then" || line == "if [ -f ~/.bashrc ]; then"):
			inGuard = true
		case inGuard && line == "fi":
			inGuard = false
		case SafeSettingLine(line) && !inGuard:
		default:
			return Unsupported(host, identity)
		}
	}
	if sources == 1 && !inGuard {
		return nil
	}
	return Conflict(host, identity, "alias_source_unknown", "The login shell does not have one verifiable direct .bashrc source.", nil, nil, nil)
}

func OnlyComments(text, host, identity string) *ports.LcError {
	for _, l := range NormalizedLines(text) {
		if !IsCommentOrBlank(l.Line) {
			return Unsupported(host, identity)
		}
	}
	return nil
}

type Candidate struct {
	Profile     string
	Original    string
	Replacement string
}

func has(s Snapshot, key string) bool { return s.Files[key] != nil }

func SourceCandidate(s Snapshot, name, probe, host string) (Candidate, *ports.LcError) {
	unknown := func(msg string) (Candidate, *ports.LcError) {
		return Candidate{}, Conflict(host, name, "alias_source_unknown", msg, nil, nil, nil)
	}
	shell := path.Base(s.Shell)
	if !strings.HasPrefix(s.Shell, "/") {
		return unknown("The host did not report an absolute login-shell path.")
	}
	var profile string
	var target *WorkerFile
	switch shell {
	case "bash":
		selected := ""
		for _, k := range []string{"bash_profile", "bash_login", "profile"} {
			if has(s, k) {
				selected = k
				break
			}
		}
		if selected == "" {
			return unknown("The login shell has no verifiable startup file.")
		}
		startup, err := RequiredFile(s, selected, host, name)
		if err != nil {
			return Candidate{}, err
		}
		if !SafeMeta(startup, s.HomeUID) {
			return unknown("A login startup file has unsafe ownership or permissions.")
		}
		if startup.Text == nil {
			return Candidate{}, Unsupported(host, name)
		}
		if err := ProfileUsesBashrc(*startup.Text, host, name); err != nil {
			return Candidate{}, err
		}
		if has(s, "bash_aliases") {
			return unknown("A separate .bash_aliases source makes this alias origin ambiguous.")
		}
		f, err := RequiredFile(s, "bashrc", host, name)
		if err != nil {
			return Candidate{}, err
		}
		profile, target = "bashrc", f
	case "zsh":
		for _, k := range []string{"zshenv", "zprofile", "zlogin"} {
			f := s.Files[k]
			if f == nil {
				continue
			}
			if !SafeMeta(f, s.HomeUID) {
				return unknown("A login startup file has unsafe ownership or permissions.")
			}
			if f.Text == nil {
				return Candidate{}, Unsupported(host, name)
			}
			if err := OnlyComments(*f.Text, host, name); err != nil {
				return Candidate{}, err
			}
		}
		f, err := RequiredFile(s, "zshrc", host, name)
		if err != nil {
			return Candidate{}, err
		}
		profile, target = "zshrc", f
	default:
		return unknown("Only bash and zsh startup sources are supported.")
	}
	if !SafeMeta(target, s.HomeUID) {
		return unknown("The candidate startup file has unsafe ownership or permissions.")
	}
	if target.Text == nil {
		return Candidate{}, Unsupported(host, name)
	}
	original := *target.Text
	type match struct {
		index int
		raw   string
		body  string
	}
	var matches []match
	lines := NormalizedLines(original)
	for _, l := range lines {
		if IsCommentOrBlank(l.Line) {
			continue
		}
		if def, ok := DirectAliasLine(l.Line); ok {
			if def.Name == name && (def.Quote != '\'' || !ValidAliasBody(def.Body)) {
				return Candidate{}, Unsupported(host, name)
			}
			if def.Name == name {
				matches = append(matches, match{l.Index, l.Raw, def.Body})
			}
		} else if SafeSettingLine(l.Line) {
			continue
		} else {
			return Candidate{}, Unsupported(host, name)
		}
	}
	if len(matches) == 0 {
		return unknown("No direct definition was found in the supported startup file.")
	}
	if len(matches) != 1 {
		return Candidate{}, Conflict(host, name, "alias_definition_duplicate", "More than one direct definition matches this alias.", nil, nil, nil)
	}
	m := matches[0]
	active, found, err := ParseProbe(probe, name, host)
	if err != nil {
		return Candidate{}, err
	}
	if !found {
		return unknown("The login shell did not report the expected alias.")
	}
	if active != m.body {
		return Candidate{}, Conflict(host, name, "identity_source_mismatch", "The active shell alias does not match its startup-file definition.", nil, nil, nil)
	}
	start := 0
	for _, l := range lines[:m.index] {
		start += len(l.Raw)
	}
	end := start + len(m.raw)
	return Candidate{Profile: profile, Original: original, Replacement: original[:start] + original[end:]}, nil
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func ParseProbe(output, name, host string) (string, bool, *ports.LcError) {
	var body string
	found := false
	aliasPrefix, barePrefix := "alias "+name+"=", name+"="
	for _, line := range rustLines(output) {
		if !strings.HasPrefix(line, aliasPrefix) && !strings.HasPrefix(line, barePrefix) {
			continue
		}
		parsed, ok := ProbeAliasLine(line, name)
		if !ok || !ValidAliasBody(parsed) {
			return "", false, Unsupported(host, name)
		}
		if found {
			return "", false, Conflict(host, name, "alias_definition_duplicate", "The login shell reported duplicate alias definitions.", nil, nil, nil)
		}
		body, found = parsed, true
	}
	return body, found, nil
}

func Digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func ProbeScript(name string) string {
	return "alias " + name + "; printf '%s\\n' '" + ProbeSentinel + "'"
}

func ProbeOutput(output, host, name string) (string, *ports.LcError) {
	lines := rustLines(output)
	seen := false
	var kept []string
	for _, l := range lines {
		if l == ProbeSentinel {
			seen = true
			continue
		}
		kept = append(kept, l)
	}
	if !seen {
		return "", Conflict(host, name, "alias_probe_failed", "The login shell did not complete the alias verification command.", nil, nil, nil)
	}
	return strings.Join(kept, "\n"), nil
}
