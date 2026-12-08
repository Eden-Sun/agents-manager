package judge

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

func titleOf(text string) string {
	line := text
	for _, l := range lines(text) {
		if strings.TrimSpace(l) != "" {
			line = l
			break
		}
	}
	return truncate(collapse(Mask(line)), 180)
}

func summarize(text string) string {
	var out strings.Builder
	fence := false
	for _, line := range lines(Mask(text)) {
		if strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "```") {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		clean := strings.Map(func(r rune) rune {
			switch r {
			case '#', '*', '>', '`', '|':
				return -1
			}
			return r
		}, line)
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(strings.TrimSpace(clean))
	}
	return truncate(collapse(out.String()), SummaryChars)
}

func collapse(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func truncate(text string, max int) string {
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	return string([]rune(text)[:max])
}

func pathsOf(text string) []string {
	var out []string
	seps := func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("`()[],;\"'|<>:", r)
	}
	for _, tok := range strings.FieldsFunc(text, seps) {
		tok = strings.TrimFunc(tok, func(r rune) bool {
			return !isASCIIAlnum(r) && r != '/' && r != '.' && r != '_' && r != '-'
		})
		if len(tok) < 4 || len(tok) > 200 {
			continue
		}
		extOK := false
		for _, e := range []string{".rs", ".ts", ".tsx", ".sh", ".py", ".toml", ".md"} {
			if strings.HasSuffix(tok, e) {
				extOK = true
				break
			}
		}
		if !extOK || containsString(out, tok) {
			continue
		}
		out = append(out, tok)
		if len(out) == 8 {
			break
		}
	}
	return out
}

func issueNumbers(text string) []string {
	var out []string
	chars := []rune(text)
	for i := 0; i < len(chars); {
		if chars[i] == '#' {
			if n, ok := digitsAt(chars, i+1); ok {
				out = pushNum(out, n)
				i += 1 + utf8.RuneCountInString(n)
				continue
			}
		}
		i++
	}
	tokens := strings.FieldsFunc(text, func(r rune) bool {
		return !isASCIIAlnum(r) && r != '-' && r != '_'
	})
	for _, tok := range tokens {
		if n, ok := strings.CutPrefix(tok, "issue-"); ok && isIssueNum(n) {
			out = pushNum(out, n)
		}
		if idx := strings.LastIndex(tok, "-g"); idx >= 0 {
			n := tok[idx+2:]
			if isIssueNum(n) && strings.HasSuffix(tok, "-g"+n) {
				out = pushNum(out, n)
			}
		}
	}
	return out
}

func digitsAt(chars []rune, start int) (string, bool) {
	if start >= len(chars) || !isASCIIDigit(chars[start]) {
		return "", false
	}
	var n strings.Builder
	for _, c := range chars[start:] {
		if isASCIIDigit(c) {
			n.WriteRune(c)
			if n.Len() > 6 {
				return "", false
			}
		} else if isASCIIAlnum(c) || c == '_' {
			return "", false
		} else {
			break
		}
	}
	s := n.String()
	return s, isIssueNum(s)
}

func isIssueNum(s string) bool {
	if s == "" || len(s) > 6 || s[0] == '0' {
		return false
	}
	for _, c := range s {
		if !isASCIIDigit(c) {
			return false
		}
	}
	return true
}

func pushNum(out []string, n string) []string {
	if containsString(out, n) {
		return out
	}
	return append(out, n)
}

func containsString(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

func basename(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func branchOf(cwd string) (string, bool) {
	if b, ok := gitHeadBranch(cwd); ok {
		return b, true
	}
	return worktreeDirname(cwd)
}

func gitHeadBranch(cwd string) (string, bool) {
	git := filepath.Join(cwd, ".git")
	var head string
	if st, err := os.Stat(git); err == nil && st.Mode().IsRegular() {
		txt, err := os.ReadFile(git)
		if err != nil {
			return "", false
		}
		dir, ok := strings.CutPrefix(strings.TrimSpace(string(txt)), "gitdir:")
		if !ok {
			return "", false
		}
		dir = strings.TrimSpace(dir)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		head = filepath.Join(dir, "HEAD")
	} else if st, err := os.Stat(git); err == nil && st.IsDir() {
		head = filepath.Join(git, "HEAD")
	} else {
		return "", false
	}
	raw, err := os.ReadFile(head)
	if err != nil {
		return "", false
	}
	text := strings.TrimSpace(string(raw))
	if rest, ok := strings.CutPrefix(text, "ref:"); ok {
		text = strings.TrimSpace(rest)
	}
	b, ok := strings.CutPrefix(text, "refs/heads/")
	if !ok || b == "" {
		return "", false
	}
	return b, true
}

func worktreeDirname(cwd string) (string, bool) {
	parts := strings.Split(cwd, ".claude/worktrees/")
	if len(parts) < 2 {
		return "", false
	}
	name := strings.Split(parts[1], "/")[0]
	if name == "" {
		return "", false
	}
	return name, true
}
