package hosts

import (
	"fmt"
	"strings"
	"unicode"
)

func RemoteCanonicalDirScript(path string) string {
	target := SHQuote(path)
	switch {
	case path == "~":
		target = `"$HOME"`
	case strings.HasPrefix(path, "~/"):
		target = `"$HOME"/` + SHQuote(path[2:])
	}
	return "cd -- " + target + " 2>/dev/null && pwd -P || printf 'AM_ERR\\n'"
}

func ParseCanonicalDir(out, path string) (string, error) {
	lines := rustLines(out)
	var line string
	switch {
	case len(lines) == 1 && !hasControl(lines[0]):
		line = lines[0]
	case len(lines) > 0:
		return "", fmt.Errorf("remote directory path has control characters or several lines: %s", path)
	}
	if line == "" || line == "AM_ERR" {
		return "", fmt.Errorf("remote directory does not exist: %s", path)
	}
	return line, nil
}

func RemoteCanonicalDir(run func(script string) (string, error), path string) (string, error) {
	out, err := run(RemoteCanonicalDirScript(path))
	if err != nil {
		return "", err
	}
	return ParseCanonicalDir(out, path)
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
