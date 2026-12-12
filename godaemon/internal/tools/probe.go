package tools

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/idalias"
)

func trimSpace(s string) string {
	return strings.TrimFunc(s, unicode.IsSpace)
}

func trimEnd(s string) string {
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

func rustLines(s string) []string {
	lines := strings.Split(s, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

const probeHead = `
# Login-shell ` + "`command -v`" + ` prints ` + "`alias claude=...`" + ` when the rc defines one. That string is
# non-empty, so the fallback was skipped and the case wiped it — the tool looked missing (#666).
# Only an absolute path counts; anything else is cleared before the non-interactive fallback.
am_abs() {
  _p=$( "${SHELL:-/bin/sh}" -lic "command -v $1" 2>/dev/null | tail -1 )
  case "$_p" in /*) ;; *) _p="" ;; esac
  [ -n "$_p" ] || _p=$(command -v "$1" 2>/dev/null)
  case "$_p" in /*) ;; *) _p="" ;; esac
  printf '%s' "$_p"
}
for k in claude codex grok agy muse; do
  p=$(am_abs "$k")
  printf 'AM_PATH %s %s\n' "$k" "$p"
  if [ -n "$p" ]; then
    v=$( MUSE_NO_AUTO_UPDATE=1 "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )
    printf 'AM_VER %s %s\n' "$k" "$v"
  fi
done
CD="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
if [ -f "$CD/.credentials.json" ]; then
  printf 'AM_LOGIN claude 1\n'
elif command -v security >/dev/null 2>&1; then
  out=$(security find-generic-password -s "Claude Code-credentials" 2>&1); rc=$?
  if [ $rc -eq 0 ]; then printf 'AM_LOGIN claude 1\n'
  elif printf '%s' "$out" | grep -qi "could not be found"; then printf 'AM_LOGIN claude 0\n'
  else printf 'AM_LOGIN claude ?\n'; fi
else
  printf 'AM_LOGIN claude 0\n'
fi
if [ -f "${CODEX_HOME:-$HOME/.codex}/auth.json" ]; then printf 'AM_LOGIN codex 1\n'; else printf 'AM_LOGIN codex 0\n'; fi
printf 'AM_TZ %s\n' "$(date +%z 2>/dev/null)"
hp=$(am_abs herdr)
case "$hp" in /*) printf 'AM_HERDR %s\n' "$( "$hp" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )" ;; esac
GH="${GROK_HOME:-$HOME/.grok}"
if [ -s "$GH/auth.json" ] && grep -Eq '"[^"]+"[[:space:]]*:[[:space:]]*("[^"]+"|\{)' "$GH/auth.json" 2>/dev/null; then printf 'AM_LOGIN grok 1\n'; else printf 'AM_LOGIN grok 0\n'; fi
# agy 的憑證：Linux 是 600 的檔案；macOS 放 login Keychain（service ` + "`gemini`" + `、account ` + "`antigravity`" + `），沒有那個檔。
if [ -s "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" ] || { command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; }; then printf 'AM_LOGIN agy 1\n'; else printf 'AM_LOGIN agy 0\n'; fi
if [ -s "${XDG_CONFIG_HOME:-$HOME/.config}/muse/auth.json" ]; then printf 'AM_LOGIN muse 1\n'; else printf 'AM_LOGIN muse 0\n'; fi
`

var AliasSh = `
if al=$( "${SHELL:-/bin/sh}" -lic 'alias' 2>/dev/null </dev/null ); then
    printf '%s\n' "$al" | LC_ALL=C python3 -B -I -c ` + hosts.SHQuote(idalias.Python) + ` aliases 2>/dev/null
fi
`

var ProbeSh = probeHead + "{\n" + AliasSh + "} || :\n"

func probeBlock(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}
	rest := s[i:]
	if to == "" {
		return rest
	}
	if j := strings.Index(rest, to); j >= 0 {
		return rest[:j]
	}
	return rest
}

func ProbeHeadExcept(disabled map[string]bool) string {
	kinds := make([]string, 0, len(Kinds))
	for _, k := range Kinds {
		if !disabled[k] {
			kinds = append(kinds, k)
		}
	}
	loopAt := strings.Index(probeHead, "for k in ")
	loopLineEnd := strings.IndexByte(probeHead[loopAt:], '\n') + loopAt + 1
	loopBodyEnd := strings.Index(probeHead[loopLineEnd:], "done\n") + loopLineEnd + len("done\n")
	var b strings.Builder
	b.WriteString(probeHead[:loopAt])
	b.WriteString("for k in " + strings.Join(kinds, " ") + "; do\n")
	b.WriteString(probeHead[loopLineEnd:loopBodyEnd])
	if !disabled["claude"] {
		b.WriteString(probeBlock(probeHead, "CD=\"${CLAUDE_CONFIG_DIR", "if [ -f \"${CODEX_HOME"))
	}
	if !disabled["codex"] {
		b.WriteString(probeBlock(probeHead, "if [ -f \"${CODEX_HOME", "printf 'AM_TZ"))
	}
	b.WriteString(probeBlock(probeHead, "printf 'AM_TZ", "GH=\"${GROK_HOME"))
	if !disabled["grok"] {
		b.WriteString(probeBlock(probeHead, "GH=\"${GROK_HOME", "# agy "))
	}
	if !disabled["agy"] {
		b.WriteString(probeBlock(probeHead, "# agy ", "if [ -s \"${XDG_CONFIG_HOME"))
	}
	if !disabled["muse"] {
		b.WriteString(probeBlock(probeHead, "if [ -s \"${XDG_CONFIG_HOME", ""))
	}
	return b.String()
}

func IsProbeScript(cmd string) bool {
	return strings.HasPrefix(strings.TrimLeft(cmd, " \t\r\n"), "# Login-shell") && strings.Contains(cmd, "am_abs()")
}

const HerdrCLISh = `hp=$( "${SHELL:-/bin/sh}" -lic "command -v herdr" 2>/dev/null | tail -1 )
case "$hp" in /*) ;; *) hp="" ;; esac
[ -n "$hp" ] || hp=$(command -v herdr 2>/dev/null)
case "$hp" in /*) ;; *) hp="" ;; esac
case "$hp" in /*) printf 'AM_HERDR %s\n' "$( "$hp" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )" ;; esac
`

func LoginAbsSh(name string) string {
	clean := name
	for i := 0; i < len(name); i++ {
		if !isNameByte(name[i]) {
			clean = ""
			break
		}
	}
	return `p=$( "${SHELL:-/bin/sh}" -lic "command -v ` + clean + `" 2>/dev/null | tail -1 ); case "$p" in /*) ;; *) p="" ;; esac; [ -n "$p" ] || p=$(command -v "` + clean + `" 2>/dev/null); case "$p" in /*) ;; *) p="" ;; esac`
}

func ParseUTCOffset(out string) *int {
	var v string
	found := false
	for _, l := range rustLines(out) {
		if rest, ok := strings.CutPrefix(trimSpace(l), "AM_TZ "); ok {
			v = trimSpace(rest)
			found = true
			break
		}
	}
	if !found || v == "" {
		return nil
	}
	sign := 1
	switch v[0] {
	case '+':
	case '-':
		sign = -1
	default:
		return nil
	}
	d := v[1:]
	if len(d) != 4 || !isDigits(d) {
		return nil
	}
	h, _ := strconv.Atoi(d[:2])
	m, _ := strconv.Atoi(d[2:])
	if h >= 24 || m >= 60 {
		return nil
	}
	secs := sign * (h*3600 + m*60)
	return &secs
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func ParseHerdrCLI(out string) *string {
	for _, l := range rustLines(out) {
		if rest, ok := strings.CutPrefix(trimSpace(l), "AM_HERDR "); ok {
			v := trimSpace(rest)
			if v == "" {
				return nil
			}
			return &v
		}
	}
	return nil
}

func ParseProbe(out string) map[string]ToolInfo {
	m := make(map[string]ToolInfo, len(Kinds))
	for _, k := range Kinds {
		m[k] = ToolInfo{}
	}
	for _, line := range rustLines(out) {
		parts := strings.SplitN(trimEnd(line), " ", 3)
		if len(parts) < 2 {
			continue
		}
		tag, kind := parts[0], parts[1]
		val := ""
		if len(parts) == 3 {
			val = trimSpace(parts[2])
		}
		t, ok := m[kind]
		if !ok {
			continue
		}
		switch tag {
		case "AM_PATH":
			if val != "" {
				t.Installed = true
				p := val
				t.Path = &p
			}
		case "AM_VER":
			if val != "" {
				v := val
				t.Version = &v
			}
		case "AM_LOGIN":
			switch val {
			case "1":
				t.LoggedIn = boolPtr(true)
			case "0":
				t.LoggedIn = boolPtr(false)
			default:
				t.LoggedIn = nil
			}
		}
		m[kind] = t
	}
	for k, t := range m {
		if !t.Installed && t.LoggedIn != nil && !*t.LoggedIn {
			t.LoggedIn = nil
			m[k] = t
		}
	}
	return m
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.'
}

func boolPtr(b bool) *bool {
	return &b
}
