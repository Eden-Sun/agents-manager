package transcriptstage

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type Outcome int

const (
	Copied Outcome = iota
	Unchanged
	KeptLongerDestination
	Diverged
)

type Staged struct {
	Outcome  Outcome
	SetAside string
}

func jsonl(path string) bool {
	return filepath.Ext(path) == ".jsonl" && filepath.Base(path) != ".jsonl"
}

func climbs(path string) bool {
	if runtime.GOOS == "windows" {
		return slices.Contains(strings.Split(strings.ReplaceAll(path, "\\", "/"), "/"), "..")
	}
	return slices.Contains(strings.Split(path, "/"), "..")
}

func HasClaudeShape(path string) bool {
	abs := strings.HasPrefix(path, "/")
	if runtime.GOOS == "windows" {
		abs = abs || len(path) >= 3 && path[1] == ':' && (path[2] == '\\' || path[2] == '/')
	}
	return !transcriptread.Preserved(path) && abs && !strings.ContainsFunc(path, unicode.IsControl) && !climbs(path) && jsonl(path) &&
		filepath.Base(filepath.Dir(filepath.Dir(path))) == "projects"
}
