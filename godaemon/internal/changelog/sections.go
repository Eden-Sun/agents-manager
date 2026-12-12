package changelog

import (
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type Section struct {
	Version string `json:"version"`
	Body    string `json:"body"`
}

type draft struct {
	version string
	lines   []string
}

func (d *draft) body() string { return strings.TrimSpace(strings.Join(d.lines, "\n")) }

func collect(md string, heading func(line string) (title string, ok bool), finish func(string) string) []Section {
	var out []Section
	var cur *draft
	flush := func() {
		if cur != nil {
			out = append(out, Section{Version: cur.version, Body: finish(cur.body())})
			cur = nil
		}
	}
	for _, line := range rustLines(md) {
		if title, ok := heading(line); ok {
			flush()
			if v, ok := triageledger.VersionString(strings.TrimSpace(title)); ok {
				cur = &draft{version: v}
			}
			continue
		}
		if cur != nil {
			cur.lines = append(cur.lines, line)
		}
	}
	flush()
	return out
}

func rustLines(s string) []string {
	var out []string
	for line := range strings.Lines(s) {
		if whole, ok := strings.CutSuffix(line, "\n"); ok {
			line = strings.TrimSuffix(whole, "\r")
		}
		out = append(out, line)
	}
	return out
}

func asIs(body string) string { return body }

func versionHeading(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "## ")
	if !ok {
		return "", false
	}
	_, ok = rstime.ParseVersion(strings.TrimSpace(rest))
	return rest, ok
}

func Parse(md string) []Section {
	return collect(md, func(line string) (string, bool) {
		if rest, ok := strings.CutPrefix(line, "## "); ok {
			return rest, true
		}
		return versionHeading(strings.TrimLeftFunc(line, unicode.IsSpace))
	}, asIs)
}

func grokSections(md string) []Section {
	return collect(md, func(line string) (string, bool) { return strings.CutPrefix(line, "# ") }, asIs)
}

func codexSections(md string) []Section {
	return collect(md, versionHeading, func(body string) string {
		lines := rustLines(body)
		if at := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "## Changelog" }); at >= 0 {
			lines = lines[:at]
		}
		return strings.TrimSpace(strings.Join(lines, "\n"))
	})
}

func SourceSections(kind, md string) []Section {
	switch kind {
	case "codex":
		return codexSections(md)
	case "grok":
		return grokSections(md)
	}
	return Parse(md)
}

func Pick(all []Section, from *string, to string) []Section {
	target, ok := rstime.ParseVersion(to)
	if !ok {
		return nil
	}
	if !slices.ContainsFunc(all, func(s Section) bool {
		v, ok := rstime.ParseVersion(s.Version)
		return ok && slices.Equal(v, target) && strings.TrimSpace(s.Body) != ""
	}) {
		return nil
	}
	var floor []uint64
	bounded := false
	if from != nil {
		floor, bounded = rstime.ParseVersion(*from)
	}
	var picked []Section
	for _, s := range all {
		v, ok := rstime.ParseVersion(s.Version)
		if !ok || slices.Compare(v, target) > 0 {
			continue
		}
		if bounded && slices.Compare(v, floor) > 0 || !bounded && slices.Equal(v, target) {
			picked = append(picked, s)
		}
	}
	slices.SortStableFunc(picked, func(a, b Section) int { return compare(b.Version, a.Version) })
	return picked
}

func compare(a, b string) int {
	av, _ := rstime.ParseVersion(a)
	bv, _ := rstime.ParseVersion(b)
	return slices.Compare(av, bv)
}

func newest(all []Section) (string, bool) {
	best, found := "", false
	for _, s := range all {
		if _, ok := rstime.ParseVersion(s.Version); !ok {
			continue
		}
		if !found || compare(s.Version, best) >= 0 {
			best, found = s.Version, true
		}
	}
	return best, found
}
