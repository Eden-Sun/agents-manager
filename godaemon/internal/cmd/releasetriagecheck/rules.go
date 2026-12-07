package releasetriagecheck

import (
	"strings"
	"unicode"
	"unicode/utf8"

	_ "embed"

	"github.com/BurntSushi/toml"
)

//go:embed rules.toml
var rulesTOML string

type rule struct {
	Name          string   `toml:"name"`
	Category      string   `toml:"category"`
	Kind          string   `toml:"kind"`
	Patterns      []string `toml:"patterns"`
	CaseSensitive *bool    `toml:"case_sensitive"`
}

type profile struct {
	HardDrop []rule `toml:"hard_drop"`
	SoftDrop []rule `toml:"soft_drop"`
	Verbs    []rule `toml:"verbs"`
	Kept     []rule `toml:"kept"`
}

type rulesFile struct {
	Claude profile `toml:"claude"`
	Codex  profile `toml:"codex"`
	Agy    profile `toml:"agy"`
	Grok   profile `toml:"grok"`
}

type Classification struct {
	Bucket     Bucket
	Categories []string
	Rules      []string
}

var rules = loadRules()

func loadRules() rulesFile {
	var f rulesFile
	if _, err := toml.Decode(rulesTOML, &f); err != nil {
		panic("release_triage/rules.toml 解析失敗: " + err.Error())
	}
	return f
}

func profileFor(kind string) (*profile, bool) {
	switch kind {
	case "claude":
		return &rules.Claude, true
	case "codex":
		return &rules.Codex, true
	case "agy":
		return &rules.Agy, true
	case "grok":
		return &rules.Grok, true
	}
	return nil, false
}

func supported(kind string) bool {
	_, ok := profileFor(kind)
	return ok
}

func isWordChar(c rune) bool {
	return unicode.IsLetter(c) || unicode.IsNumber(c) || c == '_'
}

func findBounded(hay, needle string, before, after, caseSensitive bool) bool {
	if needle == "" {
		return false
	}
	h, n := hay, needle
	if !caseSensitive {
		h, n = strings.ToLower(hay), strings.ToLower(needle)
	}
	for start := 0; start <= len(h); {
		k := strings.Index(h[start:], n)
		if k < 0 {
			return false
		}
		i := start + k
		end := i + len(n)
		okBefore := !before || i == 0 || !isWordAt(h[:i], true)
		okAfter := !after || end >= len(h) || !isWordAt(h[end:], false)
		if okBefore && okAfter {
			return true
		}
		start = i + len(n)
	}
	return false
}

func isWordAt(s string, last bool) bool {
	var r rune
	if last {
		r, _ = utf8.DecodeLastRuneInString(s)
	} else {
		r, _ = utf8.DecodeRuneInString(s)
	}
	return isWordChar(r)
}

func hasFlag(text string) bool {
	for i := 0; ; {
		k := strings.Index(text[i:], "--")
		if k < 0 {
			return false
		}
		at := i + k
		prevOK := at == 0 || !isASCIIAlnumOrDash(text[at-1])
		rest := text[at+2:]
		nameLen := 0
		for nameLen < len(rest) && isFlagByte(rest[nameLen]) {
			nameLen++
		}
		if prevOK && nameLen >= 2 && rest != "" && rest[0] >= 'a' && rest[0] <= 'z' {
			return true
		}
		i = at + 2
	}
}

func isASCIIAlnumOrDash(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-'
}

func isFlagByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
}

func hasEnv(text string, prefixes []string) bool {
	toks := strings.FieldsFunc(text, func(c rune) bool {
		return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_')
	})
	for _, tok := range toks {
		if !allUpperDigitUnderscore(tok) {
			continue
		}
		for _, p := range prefixes {
			if len(tok) > len(p) && strings.HasPrefix(tok, p) {
				return true
			}
		}
	}
	return false
}

func allUpperDigitUnderscore(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func hasCamelTick(text string) bool {
	parts := strings.Split(text, "`")
	for i := 1; i < len(parts); i += 2 {
		span := parts[i]
		if span == "" || !(span[0] >= 'a' && span[0] <= 'z') {
			continue
		}
		alnum, upper := true, false
		for j := 0; j < len(span); j++ {
			c := span[j]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
				alnum = false
				break
			}
			if c >= 'A' && c <= 'Z' {
				upper = true
			}
		}
		if alnum && upper {
			return true
		}
	}
	return false
}

func ruleMatches(r rule, text string) bool {
	cs := r.Kind == "exact"
	if r.CaseSensitive != nil {
		cs = *r.CaseSensitive
	}
	switch r.Kind {
	case "prefix":
		for _, p := range r.Patterns {
			if cs && strings.HasPrefix(text, p) || !cs && strings.HasPrefix(strings.ToLower(text), strings.ToLower(p)) {
				return true
			}
		}
	case "contains":
		return anyPattern(r.Patterns, func(p string) bool { return findBounded(text, p, false, false, cs) })
	case "word":
		return anyPattern(r.Patterns, func(p string) bool { return findBounded(text, p, true, false, cs) })
	case "exact":
		return anyPattern(r.Patterns, func(p string) bool { return findBounded(text, p, true, true, cs) })
	case "flag":
		return hasFlag(text)
	case "env":
		return hasEnv(text, r.Patterns)
	case "camel":
		return hasCamelTick(text)
	}
	return false
}

func anyPattern(patterns []string, match func(string) bool) bool {
	for _, p := range patterns {
		if match(p) {
			return true
		}
	}
	return false
}

func hits(rs []rule, text string) []rule {
	var out []rule
	for _, r := range rs {
		if ruleMatches(r, text) {
			out = append(out, r)
		}
	}
	return out
}

func names(rs []rule) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

func classify(kind, text string) (Classification, bool) {
	p, ok := profileFor(kind)
	if !ok {
		return Classification{}, false
	}
	if hard := hits(p.HardDrop, text); len(hard) > 0 {
		return Classification{Bucket: BucketDropped, Categories: []string{}, Rules: names(hard)}, true
	}
	kept := append(hits(p.Verbs, text), hits(p.Kept, text)...)
	if len(kept) > 0 {
		var categories []string
		for _, r := range kept {
			if r.Category != "" && !containsString(categories, r.Category) {
				categories = append(categories, r.Category)
			}
		}
		if categories == nil {
			categories = []string{}
		}
		return Classification{Bucket: BucketKept, Categories: categories, Rules: names(kept)}, true
	}
	if soft := hits(p.SoftDrop, text); len(soft) > 0 {
		return Classification{Bucket: BucketDropped, Categories: []string{}, Rules: names(soft)}, true
	}
	return Classification{Bucket: BucketUnmatched, Categories: []string{}, Rules: []string{}}, true
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
