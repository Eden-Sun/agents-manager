package releasetriagecheck

import (
	"sort"
	"strings"
	"unicode"
)

type Section struct {
	Version string
	Body    string
}

type sectionAcc struct {
	version string
	body    []string
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	last := len(parts) - 1
	if parts[last] == "" {
		parts = parts[:last]
	}
	for i := range parts {
		if i < len(parts)-1 || strings.HasSuffix(s, "\n") {
			parts[i] = strings.TrimSuffix(parts[i], "\r")
		}
	}
	return parts
}

func flushSection(cur **sectionAcc, out []Section) []Section {
	if *cur == nil {
		return out
	}
	s := Section{Version: (*cur).version, Body: strings.TrimSpace(strings.Join((*cur).body, "\n"))}
	*cur = nil
	return append(out, s)
}

func parseChangelog(md string) []Section {
	var out []Section
	var cur *sectionAcc
	for _, line := range rustLines(md) {
		heading, isHeading := "", false
		if r, ok := strings.CutPrefix(line, "## "); ok {
			heading, isHeading = r, true
		} else if r, ok := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "## "); ok {
			if _, vok := versionString(strings.TrimSpace(r)); vok {
				heading, isHeading = r, true
			}
		}
		if isHeading {
			out = flushSection(&cur, out)
			if v, ok := versionString(strings.TrimSpace(heading)); ok {
				cur = &sectionAcc{version: v}
			}
			continue
		}
		if cur != nil {
			cur.body = append(cur.body, line)
		}
	}
	return flushSection(&cur, out)
}

func grokSections(md string) []Section {
	var out []Section
	var cur *sectionAcc
	for _, line := range rustLines(md) {
		if r, ok := strings.CutPrefix(line, "# "); ok {
			out = flushSection(&cur, out)
			if v, vok := versionString(strings.TrimSpace(r)); vok {
				cur = &sectionAcc{version: v}
			}
			continue
		}
		if cur != nil {
			cur.body = append(cur.body, line)
		}
	}
	return flushSection(&cur, out)
}

func cutCodexBody(body string) string {
	var keep []string
	for _, line := range rustLines(body) {
		if strings.TrimSpace(line) == "## Changelog" {
			break
		}
		keep = append(keep, line)
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

func codexSections(md string) []Section {
	var out []Section
	var cur *sectionAcc
	flush := func() {
		if cur == nil {
			return
		}
		out = append(out, Section{Version: cur.version, Body: cutCodexBody(strings.Join(cur.body, "\n"))})
		cur = nil
	}
	for _, line := range rustLines(md) {
		if r, ok := strings.CutPrefix(line, "## "); ok {
			if v, vok := versionString(strings.TrimSpace(r)); vok {
				flush()
				cur = &sectionAcc{version: v}
				continue
			}
		}
		if cur != nil {
			cur.body = append(cur.body, line)
		}
	}
	flush()
	return out
}

func sourceSections(kind, md string) []Section {
	switch kind {
	case "codex":
		return codexSections(md)
	case "grok":
		return grokSections(md)
	default:
		return parseChangelog(md)
	}
}

func pickSections(all []Section, from *string, to string) []Section {
	toV := parseVer(to)
	if !toV.ok {
		return nil
	}
	found := false
	for _, s := range all {
		if cmpVer(parseVer(s.Version), toV) == 0 && strings.TrimSpace(s.Body) != "" {
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	var fromV ver
	if from != nil {
		fromV = parseVer(*from)
	}
	var picked []Section
	for _, s := range all {
		v := parseVer(s.Version)
		if !v.ok || cmpVer(v, toV) > 0 {
			continue
		}
		if fromV.ok {
			if cmpVer(v, fromV) > 0 {
				picked = append(picked, s)
			}
		} else if cmpVer(v, toV) == 0 {
			picked = append(picked, s)
		}
	}
	sort.SliceStable(picked, func(i, j int) bool {
		return cmpVer(parseVer(picked[i].Version), parseVer(picked[j].Version)) > 0
	})
	return picked
}

func latestVersion(all []Section) (string, bool) {
	best, bestV, found := "", ver{}, false
	for _, s := range all {
		v := parseVer(s.Version)
		if !v.ok {
			continue
		}
		if !found || cmpVer(v, bestV) > 0 || (cmpVer(v, bestV) == 0 && s.Version > best) {
			best, bestV, found = s.Version, v, true
		}
	}
	return best, found
}
