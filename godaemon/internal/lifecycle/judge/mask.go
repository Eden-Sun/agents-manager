package judge

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const wrappers = "\"'`,;()[]{}<>"

var keyPrefixes = []string{"sk-", "ghp_", "gho_", "ghs_", "github_pat_", "xoxb-", "xoxa-", "xoxp-", "AKIA"}

var secretNames = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "AUTHORIZATION", "COOKIE", "CREDENTIAL"}

func maskLine(line string) string {
	var out strings.Builder
	secretNext, named := false, false
	for _, piece := range splitKeepWS(line) {
		if strings.IndexFunc(piece, func(c rune) bool { return !unicode.IsSpace(c) }) < 0 {
			out.WriteString(piece)
			continue
		}
		up := asciiUpper(bare(piece))
		if (named || secretNext) && up != "" && strings.Trim(up, "=:") == "" {
			secretNext, named = true, false
			out.WriteString(piece)
			continue
		}
		if value := strings.TrimLeft(up, "=:"); named && value != up {
			sep := strings.IndexAny(piece, "=:")
			lead, trail := wrapping(piece[sep+len(up)-len(value):])
			out.WriteString(piece[:sep+len(up)-len(value)] + lead + Redacted + trail)
			secretNext, named = value == "BEARER" || value == "BASIC" || value == "DIGEST", false
			continue
		}
		scheme := up == "BEARER" || up == "BASIC" || up == "DIGEST" || up == "TOKEN"
		var masked string
		if secretNext && !scheme {
			lead, trail := wrapping(piece)
			masked = lead + Redacted + trail
		} else {
			masked = maskWord(piece)
		}
		secretNext = scheme || ((strings.HasSuffix(up, "=") || strings.HasSuffix(up, ":")) && containsSecretName(up))
		named = containsSecretName(up) && !strings.ContainsAny(up, "=:")
		out.WriteString(masked)
	}
	return out.String()
}

func splitKeepWS(line string) []string {
	var pieces []string
	start := 0
	seen := false
	prevWS := false
	for i, c := range line {
		isWS := unicode.IsSpace(c)
		if seen && prevWS != isWS {
			pieces = append(pieces, line[start:i])
			start = i
		}
		prevWS = isWS
		seen = true
	}
	if start < len(line) {
		pieces = append(pieces, line[start:])
	}
	return pieces
}

func containsSecretName(s string) bool {
	for _, n := range secretNames {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func bare(word string) string {
	return strings.Trim(word, wrappers)
}

func wrapping(word string) (string, string) {
	lead := len(word) - len(strings.TrimLeft(word, wrappers))
	trail := len(word) - len(strings.TrimRight(word, wrappers))
	if lead+trail >= len(word) {
		return word, ""
	}
	return word[:lead], word[len(word)-trail:]
}

func maskWord(word string) string {
	b := bare(word)
	for _, p := range keyPrefixes {
		if strings.HasPrefix(b, p) && len(b) >= 12 {
			return Redacted
		}
	}
	if i := strings.IndexAny(b, "=:"); i >= 0 {
		name, value := asciiUpper(b[:i]), b[i+1:]
		if value != "" && containsSecretName(name) {
			return b[:i] + b[i:i+1] + Redacted
		}
	}
	if masked, ok := maskQuery(b); ok {
		lead, trail := wrapping(word)
		return lead + masked + trail
	}
	at := strings.LastIndex(b, "@")
	if at >= 0 && !strings.HasPrefix(b, "@") {
		userinfo := at > 0 && strings.Contains(b[:at], ":")
		if userinfo || strings.Contains(b[at+1:], ".") {
			return Redacted
		}
	}
	if looksRandom(b) || looksJWT(b) {
		return Redacted
	}
	if i, n, ok := homePrefix(word); ok {
		rest := word[i+n:]
		end := strings.IndexByte(rest, '/')
		if end < 0 {
			end = len(rest)
		}
		return word[:i] + "~" + rest[end:]
	}
	return word
}

func homePrefix(word string) (int, int, bool) {
	best, n := -1, 0
	if i := strings.Index(word, "/Users/"); i >= 0 {
		best, n = i, len("/Users/")
	}
	for from := 0; from < len(word); {
		j := strings.Index(word[from:], "/home/")
		if j < 0 {
			break
		}
		i := from + j
		prev := word[:i]
		r, _ := utf8.DecodeLastRuneInString(prev)
		if prev == "" || !(isASCIIAlnum(r) || r == '.' || r == '-' || r == '_') {
			if best < 0 || i < best {
				best, n = i, len("/home/")
			}
			break
		}
		from = i + 1
	}
	return best, n, best >= 0
}

func maskQuery(word string) (string, bool) {
	head, query, ok := strings.Cut(word, "?")
	if !ok {
		return "", false
	}
	var out strings.Builder
	out.WriteString(head)
	out.WriteByte('?')
	changed := false
	for i, seg := range strings.Split(query, "&") {
		if i > 0 {
			out.WriteByte('&')
		}
		name, value, has := strings.Cut(seg, "=")
		if has && value != "" && querySecret(asciiUpper(name)) {
			out.WriteString(name)
			out.WriteByte('=')
			out.WriteString(Redacted)
			changed = true
			continue
		}
		out.WriteString(seg)
	}
	if !changed {
		return "", false
	}
	return out.String(), true
}

func querySecret(name string) bool {
	if containsSecretName(name) {
		return true
	}
	switch name {
	case "KEY", "AUTH", "SIG", "SIGNATURE", "CODE":
		return true
	}
	return false
}

func looksJWT(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 && len(parts) != 5 {
		return false
	}
	if !(strings.HasPrefix(parts[0], "eyJ") || strings.HasPrefix(parts[0], "eyA")) || len(parts[0]) < 12 {
		return false
	}
	for _, p := range parts {
		if !isB64URL(p) {
			return false
		}
	}
	return len(parts) == 5 || len(parts[1]) >= 8
}

func isB64URL(p string) bool {
	for _, c := range p {
		if !(isASCIIAlnum(c) || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func looksRandom(s string) bool {
	if utf8.RuneCountInString(s) < 32 {
		return false
	}
	digits, letters := 0, 0
	for _, c := range s {
		if !(isASCIIAlnum(c) || strings.ContainsRune("+/=_-", c)) {
			return false
		}
		if isASCIIDigit(c) {
			digits++
		}
		if isASCIIAlpha(c) {
			letters++
		}
	}
	return digits >= 4 && letters >= 4 && !strings.Contains(s, "__") && strings.Count(s, "_")+strings.Count(s, "-") < 4
}
