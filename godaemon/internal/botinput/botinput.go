package botinput

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	MaxEnvEntries    = 128
	maxEnvValueBytes = 8 * 1024
	maxModelBytes    = 128
	maxLabelChars    = 64
)

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func IsInvisibleFormatChar(c rune) bool {
	return c == '\u061c' ||
		(c >= '\u200b' && c <= '\u200f') ||
		(c >= '\u202a' && c <= '\u202e') ||
		(c >= '\u2060' && c <= '\u2064') ||
		(c >= '\u2066' && c <= '\u2069') ||
		c == '\ufeff'
}

func anyRune(s string, f func(rune) bool) bool {
	return strings.IndexFunc(s, f) >= 0
}

func CheckMetaModel(kind, model string) *ports.LcError {
	if muse.ForbiddenMetaModel(kind, model) {
		return bad(muse.ForbiddenMetaMessage(kind, model))
	}
	if kind == kinds.MuseClaude && strings.TrimSpace(model) != "" && !muse.IsClaudeAPIModel(model) {
		return bad("拒絕：kind muse-claude 只允許 muse-ember-1.1-api（Muse (Claude)）")
	}
	return nil
}

func CheckModel(model string) *ports.LcError {
	m := strings.TrimSpace(model)
	if m == "" {
		return nil
	}
	if len(m) > maxModelBytes {
		return bad(fmt.Sprintf("model is too long (max %d bytes)", maxModelBytes))
	}
	if strings.HasPrefix(m, "-") {
		return bad("model must not start with `-` (it would be read as a CLI flag)")
	}
	if anyRune(m, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) || IsInvisibleFormatChar(c) }) {
		return bad("model must not contain whitespace or control characters")
	}
	return nil
}

func truncChars(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

func CheckEnv(env map[string]string) *ports.LcError {
	if len(env) > MaxEnvEntries {
		return bad(fmt.Sprintf("env has too many entries (max %d)", MaxEnvEntries))
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := env[k]
		if !tools.ValidEnvName(k) {
			return bad(fmt.Sprintf("env key `%s` is not a valid variable name ([A-Za-z_][A-Za-z0-9_]*)", truncChars(k, 40)))
		}
		if strings.HasPrefix(k, "AM_") {
			return bad(fmt.Sprintf("env key `%s` is reserved (AM_* is set by the daemon)", k))
		}
		if len(v) > maxEnvValueBytes {
			return bad(fmt.Sprintf("env `%s` value is too long (max %d bytes)", k, maxEnvValueBytes))
		}
		if anyRune(v, unicode.IsControl) {
			return bad(fmt.Sprintf("env `%s` value must not contain control characters", k))
		}
	}
	return nil
}

func CheckArgs(args []string) *ports.LcError {
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return bad("args must not contain NUL")
		}
	}
	return nil
}

func CheckProjectLabel(label string) *ports.LcError {
	if utf8.RuneCountInString(label) > maxLabelChars {
		return bad(fmt.Sprintf("project label is too long (max %d characters)", maxLabelChars))
	}
	if anyRune(label, func(c rune) bool { return unicode.IsControl(c) || IsInvisibleFormatChar(c) }) {
		return bad("project label must not contain control or invisible characters")
	}
	return nil
}

func CheckProjectPath(raw string) *ports.LcError {
	p := strings.TrimSpace(raw)
	if p == "" {
		return bad("project path must not be empty")
	}
	if strings.ContainsRune(p, 0) {
		return bad("project path must not contain NUL")
	}
	if !(p == "~" || strings.HasPrefix(p, "~/") || filepath.IsAbs(p)) {
		return bad("project path must be absolute (or start with ~/)")
	}
	return nil
}

func CheckRemoteProjectPath(raw string) *ports.LcError {
	p := strings.TrimSpace(raw)
	if p == "" {
		return bad("project path must not be empty")
	}
	if strings.ContainsRune(p, 0) {
		return bad("project path must not contain NUL")
	}
	if !(p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "/")) {
		return bad("project path must be absolute (or start with ~/)")
	}
	return nil
}

func CheckNewDirName(raw string) (string, *ports.LcError) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", bad("folder name must not be empty")
	}
	if name == "." || name == ".." {
		return "", bad("folder name must not be `.` or `..`")
	}
	if strings.Contains(name, "/") {
		return "", bad("folder name must not contain `/` (one folder at a time)")
	}
	if runtime.GOOS == "windows" && (strings.ContainsAny(name, `\:*?"<>|`) || strings.HasSuffix(name, ".")) {
		return "", bad("folder name contains characters Windows does not allow")
	}
	if anyRune(name, func(c rune) bool { return c == 0 || unicode.IsControl(c) || IsInvisibleFormatChar(c) }) {
		return "", bad("folder name must not contain control or invisible characters")
	}
	if len(name) > 255 {
		return "", bad("folder name is too long (max 255 bytes)")
	}
	return name, nil
}

func CheckIsDir(canonical string) *ports.LcError {
	if st, err := os.Stat(canonical); err == nil && st.IsDir() {
		return nil
	}
	return bad("project path is not a directory: " + canonical)
}
