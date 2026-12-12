package herdrintegration

import (
	"slices"
	"strconv"
	"strings"
)

const (
	StateCurrent      = "current"
	StateOutdated     = "outdated"
	StateNotInstalled = "not_installed"
	StateUnknown      = "unknown"
)

var Tracked = []string{"claude", "codex", "antigravity-cli", "grok"}

type AutoTarget struct {
	Name string
	Tool string
}

var AutoInstallTargets = []AutoTarget{{Name: "grok", Tool: "grok"}, {Name: "antigravity-cli", Tool: "agy"}}

type Row struct {
	Name             string
	State            string
	InstalledVersion *uint32
	RequiredVersion  *uint32
	Path             *string
	Detail           *string
}

func (r Row) JSON() map[string]any {
	return map[string]any{
		"name": r.Name, "state": r.State, "installed_version": optional(r.InstalledVersion),
		"required_version": optional(r.RequiredVersion), "path": optional(r.Path), "detail": optional(r.Detail),
	}
}

func optional[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

func parseVersion(s string) *uint32 {
	digits, ok := strings.CutPrefix(strings.TrimSpace(s), "v")
	if !ok {
		return nil
	}
	n, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return nil
	}
	v := uint32(n)
	return &v
}

func parseVersions(rest string) (installed, required *uint32) {
	_, after, ok := strings.Cut(rest, "(")
	if !ok {
		return nil, nil
	}
	inner, _, ok := strings.Cut(after, ")")
	if !ok {
		return nil, nil
	}
	if a, b, ok := strings.Cut(inner, "<"); ok {
		return parseVersion(a), parseVersion(b)
	}
	v := parseVersion(inner)
	return v, v
}

func ParseStatus(out string) []Row {
	found := map[string]Row{}
	for _, line := range strings.Split(out, "\n") {
		head, rest, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		words := strings.Fields(head)
		if len(words) == 0 || !slices.Contains(Tracked, words[0]) || strings.Contains(head, "(experimental)") {
			continue
		}
		row := Row{Name: words[0]}
		rest = strings.TrimSpace(rest)
		withoutPath := rest
		if i := strings.LastIndex(rest, "("); i >= 0 {
			if p, ok := strings.CutSuffix(rest[i+1:], ")"); ok && strings.Contains(p, "/") {
				row.Path = &p
				withoutPath = strings.TrimSpace(rest[:i])
			}
		}
		switch {
		case strings.HasPrefix(withoutPath, "not installed"):
			row.State = StateNotInstalled
		case strings.HasPrefix(withoutPath, "outdated"):
			row.State = StateOutdated
			row.InstalledVersion, row.RequiredVersion = parseVersions(withoutPath)
		case strings.HasPrefix(withoutPath, "current"), strings.HasPrefix(withoutPath, "up to date"), strings.HasPrefix(withoutPath, "already up to date"):
			row.State = StateCurrent
			row.InstalledVersion, row.RequiredVersion = parseVersions(withoutPath)
		default:
			row.State = StateUnknown
			row.Detail = &rest
		}
		found[row.Name] = row
	}
	rows := []Row{}
	for _, name := range Tracked {
		if row, ok := found[name]; ok {
			rows = append(rows, row)
		}
	}
	return rows
}
