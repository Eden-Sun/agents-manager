package idalias

import (
	_ "embed"
	"path"
	"regexp"
	"strings"
)

const Space = " \t\r\n\v\f"
const Blocked = "alias_contains_credentials"
const Note = "身份定義含不安全設定，請改用登入"

type Definition struct {
	Name    string
	Kind    string
	Key     string
	Env     map[string]string
	Command string
	Blocked bool
}

func Spec(name string) (kind, key string, ok bool) {
	if len(name) != 3 || name[2] < '0' || name[2] > '6' || name == "ag0" {
		return "", "", false
	}
	switch name[:2] {
	case "cc":
		return "claude", "CLAUDE_CONFIG_DIR", true
	case "co":
		return "codex", "CODEX_HOME", true
	case "gk":
		return "grok", "GROK_HOME", true
	case "ag":
		return "agy", "HOME", true
	}
	return "", "", false
}

func KindKey(kind string) string {
	switch kind {
	case "claude":
		return "CLAUDE_CONFIG_DIR"
	case "codex":
		return "CODEX_HOME"
	case "grok":
		return "GROK_HOME"
	case "agy":
		return "HOME"
	}
	return ""
}

func Trim(s string) string { return strings.Trim(s, Space) }

func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r < 128 && strings.ContainsRune(Space, r) })
}

func literal(s string) string {
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[0] == s[len(s)-1] {
		return s[1 : len(s)-1]
	}
	return s
}

var pathChars = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
var digits = regexp.MustCompile(`^[0-9]+$`)

func ValidPath(s string) bool {
	if s == "$HOME" || s == "~" {
		return true
	}
	absolute := strings.HasPrefix(s, "/")
	for _, prefix := range []string{"$HOME/", "~/", "/"} {
		if tail, ok := strings.CutPrefix(s, prefix); ok {
			s, absolute = tail, true
			break
		}
	}
	if !absolute || !pathChars.MatchString(s) {
		return false
	}
	for _, p := range strings.Split(s, "/") {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	return true
}

func ValidEnv(kind, key, value string) bool {
	if key == "CLAUDE_CODE_MAX_OUTPUT_TOKENS" {
		return kind == "claude" && digits.MatchString(value)
	}
	return key != "" && key == KindKey(kind) && ValidPath(value)
}

func flags(kind string, input []string, shell bool) ([]string, bool) {
	out := make([]string, 0, len(input))
	for i := 0; i < len(input); i++ {
		flag, value, joined := strings.Cut(input[i], "=")
		switch flag {
		case "--dangerously-skip-permissions":
			if kind != "claude" || joined {
				return nil, false
			}
		case "--dangerously-bypass-approvals-and-sandbox", "--full-auto":
			if kind != "codex" || joined {
				return nil, false
			}
		case "--settings", "--max-tokens", "--permission-mode":
			if kind != "claude" {
				return nil, false
			}
			if !joined {
				i++
				if i == len(input) {
					return nil, false
				}
				value = input[i]
			}
			if shell {
				value = literal(value)
			}
			if !(flag == "--settings" && ValidPath(value) ||
				flag == "--max-tokens" && digits.MatchString(value) ||
				flag == "--permission-mode" && (value == "default" || value == "acceptEdits" || value == "plan" || value == "dontAsk" || value == "bypassPermissions")) {
				return nil, false
			}
			if joined {
				out = append(out, flag+"="+value)
			} else {
				out = append(out, flag, value)
			}
			continue
		default:
			return nil, false
		}
		out = append(out, flag)
	}
	return out, true
}

func ValidConfig(kind string, env map[string]string, args []string) bool {
	if KindKey(kind) == "" {
		return false
	}
	for k, v := range env {
		if !ValidEnv(kind, k, v) {
			return false
		}
	}
	_, ok := flags(kind, args, false)
	return ok
}

func Parse(line string) (Definition, bool) {
	text := Trim(line)
	if name, ok := strings.CutPrefix(text, "AM_ALIAS_BLOCKED "); ok {
		kind, key, valid := Spec(Trim(name))
		return Definition{Name: Trim(name), Kind: kind, Key: key, Blocked: true}, valid
	}
	text = strings.TrimPrefix(text, "AM_ALIAS ")
	if strings.HasPrefix(text, "alias ") || strings.HasPrefix(text, "alias\t") {
		text = Trim(text[len("alias"):])
	}
	head, body, ok := strings.Cut(text, "=")
	if !ok {
		return Definition{}, false
	}
	head = Trim(head)
	name := strings.NewReplacer("'", "", "\"", "").Replace(strings.TrimSuffix(head, "+"))
	kind, key, ok := Spec(name)
	if !ok {
		return Definition{}, false
	}
	result := Definition{Name: name, Kind: kind, Key: key, Blocked: true}
	if head != name || len(body) < 2 || literal(body) == body {
		return result, true
	}
	input := words(literal(body))
	out := make([]string, 0, len(input))
	env := make(map[string]string)
	for len(input) > 0 {
		k, value, assignment := strings.Cut(input[0], "=")
		if !assignment {
			break
		}
		v := literal(value)
		if _, repeated := env[k]; repeated || !ValidEnv(kind, k, v) {
			return result, true
		}
		env[k] = v
		out = append(out, k+"="+v)
		input = input[1:]
	}
	if len(input) == 0 || (input[0] != kind && (!strings.HasPrefix(input[0], "/") || !ValidPath(input[0]) || path.Base(input[0]) != kind)) {
		return result, true
	}
	parsed, ok := flags(kind, input[1:], true)
	if !ok {
		return result, true
	}
	out = append(out, input[0])
	result.Command = strings.Join(append(out, parsed...), " ")
	result.Env, result.Blocked = env, false
	return result, true
}

func (d Definition) Line() string { return "alias " + d.Name + "='" + d.Command + "'" }

//go:embed policy.py
var Python string
