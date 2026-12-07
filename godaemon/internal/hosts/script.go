package hosts

import "strings"

func SHQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func SSHPutScript(path string) string {
	dir := "."
	if i := strings.LastIndex(path, "/"); i >= 0 && i > 0 {
		dir = path[:i]
	}
	return "d=" + SHQuote(dir) + "; p=" + SHQuote(path) + "\n" +
		"[ ! -L \"$p\" ] || { echo \"refusing: $p is a symlink\" >&2; exit 1; }\n" +
		"[ ! -L \"$d\" ] || { echo \"refusing: $d is a symlink\" >&2; exit 1; }\n" +
		"mkdir -p \"$d\" || exit 1\n" +
		"set -C\n" +
		"t=\"$d/.am-put.$$\"\n" +
		"cat > \"$t\" && mv -f \"$t\" \"$p\" || { rm -f \"$t\"; exit 1; }\n"
}

func homeWord(e string) (rest string, ok bool) {
	for _, h := range []string{"${HOME}", "$HOME", "~"} {
		if r, found := strings.CutPrefix(e, h); found && (r == "" || strings.HasPrefix(r, "/")) {
			return r, true
		}
	}
	return "", false
}

func RemotePathPrefix(remotePath string) string {
	p := strings.TrimSpace(remotePath)
	var entries []string
	for _, e := range strings.Split(p, ":") {
		if e == "" {
			continue
		}
		if rest, ok := homeWord(e); ok {
			if rest == "" {
				entries = append(entries, `"$HOME"`)
			} else {
				entries = append(entries, `"$HOME"`+SHQuote(rest))
			}
			continue
		}
		entries = append(entries, SHQuote(e))
	}
	if len(entries) == 0 {
		return ""
	}
	return "export PATH=" + strings.Join(entries, ":") + ":\"$PATH\"\n"
}

func RemotePathDirs(remotePath, home string) []string {
	out := []string{}
	for _, e := range strings.Split(strings.TrimSpace(remotePath), ":") {
		if e == "" {
			continue
		}
		if rest, ok := homeWord(e); ok {
			out = append(out, home+rest)
			continue
		}
		out = append(out, e)
	}
	return out
}
