package meetingguest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	MinVersion    = "2.1.358"
	DefaultModel  = "claude-opus-5-6"
	DefaultEffort = "low"
	FallbackModel = "claude-sonnet-5-6"

	configDirKey = "CLAUDE_CONFIG_DIR"
)

const (
	modelMissing = `"model_not_found"`
	loginMissing = `"authentication_failed"`
	loginError   = `"error":` + loginMissing
)

var errNoModel = errors.New("the login does not offer the model")

var restrictions = []string{
	"--restricted", "--strict-mcp-config", "--no-chrome", "--permission-mode", "dontAsk", "--tools", "",
}

var oneOff = []string{"-p", "--verbose", "--output-format", "stream-json", "--no-session-persistence"}

var environment = []string{
	`HOME="$HOME"`, `USER="$USER"`, `LOGNAME="$LOGNAME"`, `SHELL="$SHELL"`, `TERM="${TERM:-xterm-256color}"`,
	`LANG="${LANG:-en_US.UTF-8}"`, `TMPDIR="$TMPDIR"`, `PATH="$PATH"`,
}

type launch struct {
	dir       string
	cwd       string
	configDir string
	model     string
	effort    string
	resume    string
	session   string
	version   string
	prompt    string
}

func (l launch) claude(args ...string) string {
	out := append([]string{"env", "-i"}, environment...)
	if l.configDir != "" {
		out = append(out, configDirKey+"="+hosts.SHQuote(l.configDir))
	}
	out = append(out, "claude")
	for _, a := range [][2]string{{"--model", l.model}, {"--effort", l.effort}} {
		if a[1] != "" {
			out = append(out, a[0], hosts.SHQuote(a[1]))
		}
	}
	for _, a := range slices.Concat(restrictions, args) {
		out = append(out, hosts.SHQuote(a))
	}
	return strings.Join(out, " ")
}

func (l launch) head() string {
	return "d=" + hosts.SHQuote(l.dir) + "\n: > \"$d/began\"\ncd " + hosts.SHQuote(l.cwd) + " || { echo folder > \"$d/failed\"; exit 1; }\n"
}

func (l launch) oneOffScript() string {
	args := oneOff
	if l.resume != "" {
		args = append(slices.Clone(args), "--resume", l.resume, "--fork-session")
	}
	return l.head() + "claude --version > \"$d/version\" 2>/dev/null\n" +
		l.claude(args...) + " < \"$d/input\" > \"$d/out\" 2> \"$d/err\"\n" +
		"echo $? > \"$d/code.new\"\nmv \"$d/code.new\" \"$d/code\"\n"
}

func (l launch) guestScript() string {
	return l.head() + "v=$(claude --version 2>/dev/null)\n" +
		"[ \"$v\" = " + hosts.SHQuote(l.version) + " ] || { echo version > \"$d/failed\"; exit 1; }\n" +
		"[ -s \"$d/input\" ] && mv \"$d/input\" " + briefingFile + " || { echo input > \"$d/failed\"; exit 1; }\n" +
		"exec " + l.claude("--session-id", l.session, "--", l.prompt) + "\n"
}

type oneOffAnswer struct {
	version string
	text    string
}

func readOneOff(out string) (oneOffAnswer, error) {
	var got oneOffAnswer
	started, ended := false, false
	for _, line := range strings.Split(out, "\n") {
		var row struct {
			Type       string            `json:"type"`
			Subtype    string            `json:"subtype"`
			Tools      []json.RawMessage `json:"tools"`
			MCP        []json.RawMessage `json:"mcp_servers"`
			Permission string            `json:"permissionMode"`
			Version    string            `json:"claude_code_version"`
			Failed     bool              `json:"is_error"`
			Result     string            `json:"result"`
			Error      json.RawMessage   `json:"error"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		switch {
		case row.Type == "system" && row.Subtype == "init":
			if row.Tools == nil || row.MCP == nil || len(row.Tools) != 0 || len(row.MCP) != 0 || row.Permission != "dontAsk" {
				return got, fail(CodeNotRestricted, fmt.Errorf("the session started with %d tools, %d MCP servers, permission mode %q", len(row.Tools), len(row.MCP), row.Permission))
			}
			if !atLeast(row.Version, MinVersion) {
				return got, fail(CodeCLI, fmt.Errorf("the installed Claude Code %q is older than %s", row.Version, MinVersion))
			}
			got.version, started = row.Version, true
		case row.Type == "assistant" && string(row.Error) == modelMissing:
			return got, fail(CodeStart, errNoModel)
		case row.Type == "assistant" && string(row.Error) == loginMissing:
			return got, fail(CodeLogin, nil)
		case row.Type == "result":
			if asked := askedToLogIn(row.Result); asked && (row.Failed || isLoginError(row.Result)) {
				return got, fail(CodeLogin, nil)
			}
			if row.Failed {
				return got, fail(CodeStart, fmt.Errorf("the one-off session failed: %s", row.Subtype))
			}
			got.text, ended = strings.TrimSpace(row.Result), true
		}
	}
	if !started || !ended {
		return got, fail(CodeStart, fmt.Errorf("the one-off session gave no complete answer (started %v, ended %v)", started, ended))
	}
	return got, nil
}

func askedToLogIn(text string) bool {
	return strings.Contains(text, "Please run /login") || strings.Contains(text, "OAuth session expired")
}

func isLoginError(text string) bool {
	text = strings.TrimSpace(text)
	return askedToLogIn(text) && !strings.Contains(text, "\n") &&
		slices.ContainsFunc([]string{"Not logged in", "Please run /login", "OAuth session expired"}, func(s string) bool { return strings.HasPrefix(text, s) })
}

func showsLoginError(screen string) bool {
	lines := strings.Split(strings.ReplaceAll(screen, "\u00a0", " "), "\n")
	at := slices.IndexFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "❯ "+repeatAll[:20]) || strings.HasPrefix(l, "❯ "+repeatFirst[:20])
	})
	if at < 0 {
		return false
	}
	for _, l := range lines[at+1:] {
		text := strings.TrimLeft(l, " ")
		mark, size := utf8.DecodeRuneInString(text)
		if !strings.ContainsRune("⎿⏺●∷", mark) {
			continue
		}
		if isLoginError(text[size:]) {
			return true
		}
		if mark == '⏺' || mark == '●' {
			return false
		}
	}
	return false
}

func asksForTrust(text string) bool {
	lines := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' })
	lines = slices.DeleteFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "" })
	n := len(lines)
	return n > 2 && strings.HasPrefix(strings.TrimSpace(lines[n-1]), "enter to confirm") &&
		strings.Contains(lines[n-2]+lines[n-3], "Yes, I trust this folder")
}

func atLeast(version, least string) bool {
	have, ok := numbers(version)
	want, _ := numbers(least)
	return ok && slices.Compare(have, want) >= 0
}

func numbers(version string) ([]int, bool) {
	parts := strings.Split(version, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) == 3
}
