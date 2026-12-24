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
}

func readScript(root, rel string) string {
	return strings.Join([]string{
		"p=" + shellPath(joinRoot(root, rel)),
		`if [ -d "$p" ]; then echo AM_DIR; ls -A -- "$p"`,
		`elif [ -f "$p" ]; then s=$(wc -c < "$p" | tr -d ' ')`,
		`if [ "$s" -gt ` + strconv.Itoa(maxFile) + ` ]; then echo "AM_BIG $s"`,
		`elif [ "$(tr -d '\000' < "$p" | wc -c | tr -d ' ')" != "$s" ]; then echo AM_BINARY`,
		`else echo "AM_FILE $s"; cat -- "$p"; fi`,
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
		size, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(head, "AM_FILE ")), 10, 64)
		if err != nil || size < 0 {
			return readReply{}, errors.New("remote read returned a bad size")
		}
		if int64(len(rest)) != size || !utf8.ValidString(rest) {
			return readReply{}, errors.New("file read failed or not UTF-8")
		}
		return readReply{kind: readFile, text: rest}, nil
	default:
		return readReply{}, errors.New("remote read returned an unexpected reply")
	}
}

func createScript(root, rel string) string {
	return strings.Join([]string{
		"p=" + shellPath(joinRoot(root, rel)),
		`[ -d "$(dirname -- "$p")" ] || { echo AM_NOPARENT; exit 0; }`,
		`[ ! -e "$p" ] && [ ! -L "$p" ] || { echo AM_EXISTS; exit 0; }`,
		"set -C",
		`cat > "$p" && echo AM_OK || echo AM_FAIL`,
		"exit 0",
		"",
	}, "\n")
}

func replaceScript(root, rel string) string {
	return strings.Join([]string{
		"p=" + shellPath(joinRoot(root, rel)),
		`[ -f "$p" ] || { echo AM_MISSING; exit 0; }`,
		`cat > "$p" && echo AM_OK || echo AM_FAIL`,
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
	default:
		return errors.New("file write failed")
	}
}
