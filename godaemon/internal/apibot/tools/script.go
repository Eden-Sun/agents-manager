package tools

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func bashScript(root, command, marker string, limit int) string {
	inner := "cd " + shellPath(root) + " || exit 97\n" + command
	return strings.Join([]string{
		`rcf="${TMPDIR:-/tmp}/.am-api-rc.$$"`,
		"{ /bin/bash --noprofile --norc -c " + hosts.SHQuote(inner) + " </dev/null 2>&1; echo $? > \"$rcf\"; } | head -c " + strconv.Itoa(limit+1),
		`rc=$(cat "$rcf" 2>/dev/null); rm -f "$rcf"`,
		"printf '\\n%s%s\\n' " + hosts.SHQuote(marker) + ` "${rc:-255}"`,
		"",
	}, "\n")
}

func parseBashReply(out, marker string, limit int) (string, int, error) {
	at := strings.LastIndex(out, marker)
	if at < 0 {
		return "", 0, errors.New("remote shell did not report an exit status")
	}
	code64, err := strconv.ParseInt(strings.TrimSpace(out[at+len(marker):]), 10, 32)
	if err != nil {
		return "", 0, errors.New("remote shell reported a bad exit status")
	}
	body := strings.TrimSuffix(out[:at], "\n")
	if len(body) <= limit {
		return body, int(code64), nil
	}
	return truncateAt(body, limit) + fmt.Sprintf("\n[output truncated at %d bytes]", limit), int(code64), nil
}

type readKind int

const (
	readMissing readKind = iota
	readDir
	readFile
)

type readReply struct {
	kind  readKind
	names []string
	text  string
	fp    string
}

func statFingerprint(name string) string {
	return fmt.Sprintf("if stat -L -c %%s -- \"$p\" >/dev/null 2>&1; then %s=$(stat -L -c '%%d:%%i:%%s:%%Y:%%h:%%a:%%u:%%g' -- \"$p\"); ns=$(stat -L -c %%y -- \"$p\" 2>/dev/null | tr -d ' :'); %s=\"$%s:$ns\"; else %s=$(stat -L -f '%%d:%%i:%%z:%%Fm:%%l:%%Lp:%%u:%%g' -- \"$p\"); fi", name, name, name, name)
}

func statOwnTemp() string {
	return "if stat -L -c %s -- \"$p\" >/dev/null 2>&1; then town=$(stat -L -c '%u:%g' -- \"$t\"); else town=$(stat -L -f '%u:%g' -- \"$t\"); fi"
}

func statModeOwn() string {
	return "if stat -L -c %s -- \"$p\" >/dev/null 2>&1; then mode=$(stat -L -c %a -- \"$p\"); own=$(stat -L -c '%u:%g' -- \"$p\"); else mode=$(stat -L -f %Lp -- \"$p\"); own=$(stat -L -f '%u:%g' -- \"$p\"); fi"
}

func statLinks(name string) string {
	return "if stat -L -c %s -- \"$p\" >/dev/null 2>&1; then " + name + "=$(stat -L -c %h -- \"$p\"); else " + name + "=$(stat -L -f %l -- \"$p\"); fi"
}

func readScript(root, rel string) string {
	return strings.Join([]string{
		"p=" + shellPath(joinRoot(root, rel)),
		`if [ -d "$p" ]; then echo AM_DIR; ls -A -- "$p"`,
		`elif [ -f "$p" ]; then s=$(wc -c < "$p" | tr -d ' ')`,
		`if [ "$s" -gt ` + strconv.Itoa(maxFile) + ` ]; then echo "AM_BIG $s"`,
		`elif [ "$(tr -d '\000' < "$p" | wc -c | tr -d ' ')" != "$s" ]; then echo AM_BINARY`,
		"else " + statFingerprint("fp") + `; echo "AM_FILE $s $fp"; cat -- "$p"; fi`,
		`else echo AM_MISSING; fi`,
		"exit 0",
		"",
	}, "\n")
}

func parseReadReply(out string) (readReply, error) {
	head, rest, _ := strings.Cut(out, "\n")
	head = strings.TrimRightFunc(head, unicode.IsSpace)
	switch {
	case head == "AM_MISSING":
		return readReply{kind: readMissing}, nil
	case head == "AM_DIR":
		return readReply{kind: readDir, names: rustLines(lossyUTF8([]byte(rest)))}, nil
	case head == "AM_BINARY":
		return readReply{}, errors.New("file read failed or not UTF-8")
	case strings.HasPrefix(head, "AM_BIG "):
		return readReply{}, errors.New("file size limit exceeded")
	case strings.HasPrefix(head, "AM_FILE "):
		fields := strings.Fields(head)
		if len(fields) != 2 && len(fields) != 3 {
			return readReply{}, errors.New("remote read returned a bad size")
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || size < 0 {
			return readReply{}, errors.New("remote read returned a bad size")
		}
		if int64(len(rest)) != size || !utf8.ValidString(rest) {
			return readReply{}, errors.New("file read failed or not UTF-8")
		}
		fp := ""
		if len(fields) == 3 {
			fp = fields[2]
		}
		return readReply{kind: readFile, text: rest, fp: fp}, nil
	default:
		return readReply{}, errors.New("remote read returned an unexpected reply")
	}
}

func createScript(root, rel string, size int) string {
	return strings.Join([]string{
		"p=" + shellPath(joinRoot(root, rel)),
		`d=$(dirname -- "$p")`,
		`[ -d "$d" ] || { echo AM_NOPARENT; exit 0; }`,
		`[ ! -e "$p" ] && [ ! -L "$p" ] || { echo AM_EXISTS; exit 0; }`,
		`t=$(mktemp "$d/.am-editor.XXXXXX") || { echo AM_FAIL; exit 0; }`,
		`trap 'rm -f -- "$t"' EXIT`,
		`trap 'exit 1' HUP INT TERM`,
		`cat > "$t" || { rm -f -- "$t"; echo AM_FAIL; exit 0; }`,
		`[ "$(wc -c < "$t" | tr -d ' ')" = "` + strconv.Itoa(size) + `" ] || { rm -f -- "$t"; echo AM_FAIL; exit 0; }`,
		`chmod "$(printf '%03o' $((0666 & ~0$(umask))))" "$t" || { rm -f -- "$t"; echo AM_FAIL; exit 0; }`,
		`if ln -- "$t" "$p" 2>/dev/null; then rm -f -- "$t"; echo AM_OK; elif [ -e "$p" ] || [ -L "$p" ]; then rm -f -- "$t"; echo AM_EXISTS; elif (set -C; cat -- "$t" > "$p") 2>/dev/null; then rm -f -- "$t"; echo AM_OK; else rm -f -- "$t"; echo AM_FAIL; fi`,
		"exit 0",
		"",
	}, "\n")
}

func replaceScript(root, rel string, size int, fp string) string {
	return strings.Join([]string{
		"p=" + shellPath(joinRoot(root, rel)),
		`[ -e "$p" ] || [ -L "$p" ] || { echo AM_MISSING; exit 0; }`,
		`hops=0`,
		`while [ -L "$p" ]; do hops=$((hops + 1)); [ "$hops" -gt 40 ] && { echo AM_FAIL; exit 0; }; d=$(dirname -- "$p"); b=$(basename -- "$p"); td=$(cd -- "$d" 2>/dev/null && pwd -P) || { echo AM_FAIL; exit 0; }; link=$(readlink -- "$td/$b") || { echo AM_FAIL; exit 0; }; case "$link" in /*) p=$link ;; *) p="$td/$link" ;; esac; done`,
		`[ -f "$p" ] || { echo AM_MISSING; exit 0; }`,
		`[ -w "$p" ] || { echo AM_FAIL; exit 0; }`,
		statLinks("nl"),
		"exp=" + hosts.SHQuote(fp),
		statFingerprint("fpnow"),
		`if [ -n "$exp" ] && [ "$fpnow" != "$exp" ]; then echo AM_CHANGED; exit 0; fi`,
		`d=$(dirname -- "$p")`,
		`atomic=1`,
		`t=$(mktemp "$d/.am-editor.XXXXXX" 2>/dev/null) || { atomic=0; t=$(mktemp "${TMPDIR:-/tmp}/.am-editor.XXXXXX" 2>/dev/null) || { echo AM_FAIL; exit 0; }; }`,
		`trap 'rm -f -- "$t"' EXIT`,
		`trap 'exit 1' HUP INT TERM`,
		`cat > "$t" || { rm -f -- "$t"; echo AM_FAIL; exit 0; }`,
		`[ "$(wc -c < "$t" | tr -d ' ')" = "` + strconv.Itoa(size) + `" ] || { rm -f -- "$t"; echo AM_FAIL; exit 0; }`,
		statModeOwn(),
		`if [ "$atomic" = "1" ] && [ "$nl" = "1" ]; then chown "$own" "$t" 2>/dev/null || true; if chmod "$mode" "$t" 2>/dev/null; then ` + statOwnTemp() + "; " + statFingerprint("fpnow") + `; if [ "$town" = "$own" ] && { [ -z "$exp" ] || [ "$fpnow" = "$exp" ]; } && mv -- "$t" "$p" 2>/dev/null; then echo AM_OK; exit 0; fi; fi; fi`,
		statFingerprint("fpnow"),
		`if [ -n "$exp" ] && [ "$fpnow" != "$exp" ]; then rm -f -- "$t"; echo AM_CHANGED; exit 0; fi`,
		`chmod 600 "$t" && [ -r "$t" ] || { echo AM_FAIL; exit 0; }`,
		`cat -- "$t" > "$p" || { rm -f -- "$t"; echo AM_FAIL; exit 0; }`,
		`rm -f -- "$t"`,
		"echo AM_OK",
		"exit 0",
		"",
	}, "\n")
}

func parseWriteReply(out string) error {
	switch strings.TrimSpace(out) {
	case "AM_OK":
		return nil
	case "AM_NOPARENT", "AM_MISSING":
		return errors.New("path cannot be resolved")
	case "AM_EXISTS":
		return errors.New("path open refused")
	case "AM_CHANGED":
		return errors.New("file changed during edit")
	default:
		return errors.New("file write failed")
	}
}
