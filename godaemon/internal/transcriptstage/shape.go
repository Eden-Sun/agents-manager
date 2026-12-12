package transcriptstage

import (
	"path/filepath"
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
	return slices.Contains(strings.Split(path, "/"), "..")
}

func HasClaudeShape(path string) bool {
	return !transcriptread.Preserved(path) && strings.HasPrefix(path, "/") && !strings.ContainsFunc(path, unicode.IsControl) && !climbs(path) && jsonl(path) &&
		filepath.Base(filepath.Dir(filepath.Dir(path))) == "projects"
}
