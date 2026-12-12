package codexreset

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	fragmentSet = " \"<>`"
	pathSet     = fragmentSet + "#?{}"
	userinfoSet = pathSet + "/:;=@[\\]^|"
	querySet    = " \"#<>'"
	httpsPort   = 443
	maxPort     = 65535
)

func sourceURL(v any) string {
	if s, ok := v.(string); ok {
		if u, ok := normalizeURL(s); ok {
			return u
		}
	}
	return Source
}

func percentEncode(s, set string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f || strings.IndexByte(set, c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func percentDecode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func cutAny(s, stops string) (string, string) {
	if i := strings.IndexAny(s, stops); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

func normalizeURL(raw string) (string, bool) {
	s := strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	scheme, rest, ok := strings.Cut(s, ":")
	if !ok || !equalASCII(scheme, "https") {
		return "", false
	}
	authority, rest := cutAny(strings.TrimLeft(rest, `/\`), `/\?#`)
	userinfo := ""
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		userinfo, authority = encodeUserinfo(authority[:at]), authority[at+1:]
	}
	name, portText, _ := strings.Cut(authority, ":")
	host, ok := allowedHost(name)
	if !ok {
		return "", false
	}
	port, ok := encodePort(portText)
	if !ok {
		return "", false
	}
	path, rest := cutAny(rest, "?#")
	out := "https://" + userinfo + host + port + normalizePath(path)
	query, fragment, hasFragment := strings.Cut(rest, "#")
	if strings.HasPrefix(query, "?") {
		out += "?" + percentEncode(query[1:], querySet)
	}
	if hasFragment {
		out += "#" + percentEncode(fragment, fragmentSet)
	}
	return out, true
}

func equalASCII(s, lower string) bool {
	return len(s) == len(lower) && strings.ToLower(s) == lower
}

func allowedHost(name string) (string, bool) {
	name = percentDecode(name)
	for _, host := range []string{"x.com", "twitter.com", "codex-reset.com"} {
		if equalASCII(name, host) {
			return host, true
		}
	}
	return "", false
}

func encodeUserinfo(s string) string {
	user, password, _ := strings.Cut(s, ":")
	out := percentEncode(user, userinfoSet)
	if password != "" {
		out += ":" + percentEncode(password, userinfoSet)
	}
	if out == "" {
		return ""
	}
	return out + "@"
}

func encodePort(s string) (string, bool) {
	port := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return "", false
		}
		if port = port*10 + int(s[i]-'0'); port > maxPort {
			return "", false
		}
	}
	if s == "" || port == httpsPort {
		return "", true
	}
	return ":" + strconv.Itoa(port), true
}

func normalizePath(raw string) string {
	raw = strings.ReplaceAll(raw, `\`, "/")
	segments := strings.Split(strings.TrimPrefix(raw, "/"), "/")
	out := "/"
	for i, segment := range segments {
		last := i == len(segments)-1
		segment = percentEncode(segment, pathSet)
		switch strings.ReplaceAll(strings.ToLower(segment), "%2e", ".") {
		case "..":
			if before := strings.LastIndexByte(out[:len(out)-1], '/'); before >= 0 && !startsWithDriveLetter(out[before+1:]) {
				out = out[:before+1]
			}
		case ".":
		default:
			out += segment
			if !last {
				out += "/"
			}
		}
	}
	return out
}

func startsWithDriveLetter(s string) bool {
	if len(s) < 2 || (s[1] != ':' && s[1] != '|') {
		return false
	}
	letter := s[0] | 0x20
	return letter >= 'a' && letter <= 'z' && (len(s) == 2 || s[2] == '/')
}
