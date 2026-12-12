package transcriptstage

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode"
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
	return strings.HasPrefix(path, "/") && !strings.ContainsFunc(path, unicode.IsControl) && !climbs(path) && jsonl(path) &&
		filepath.Base(filepath.Dir(filepath.Dir(path))) == "projects"
}
