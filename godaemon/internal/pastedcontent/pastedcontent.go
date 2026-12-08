package pastedcontent

import "strings"

const open = `<pasted_content id="`

func isID(p string) bool {
	if len(p) != 4 {
		return false
	}
	for i := 0; i < len(p); i++ {
		if !(p[i] >= '0' && p[i] <= '9' || p[i] >= 'a' && p[i] <= 'f') {
			return false
		}
	}
	return true
}

func Original(text string) string {
	out, _ := original(text)
	return out
}

func original(text string) (string, bool) {
	base, changed := unwrap(text)
	if !strings.Contains(base, `<\pasted_content`) && !strings.Contains(base, `<\/pasted_content`) {
		return base, changed
	}
	base = strings.ReplaceAll(base, `<\pasted_content`, "<pasted_content")
	return strings.ReplaceAll(base, `<\/pasted_content`, "</pasted_content"), true
}

func IsSent(logged, sent string) bool {
	if logged == sent {
		return true
	}
	out, changed := original(logged)
	return changed && strings.TrimSpace(out) == strings.TrimSpace(sent)
}

func unwrap(e string) (string, bool) {
	var out strings.Builder
	n, o, found := 0, 0, false
	for {
		rel := strings.Index(e[o:], open)
		if rel < 0 {
			break
		}
		a := o + rel
		s := a + len(open)
		if len(e) < s+4 || !isID(e[s:s+4]) || !strings.HasPrefix(e[s+4:], "\">\n") {
			o = s
			continue
		}
		id := e[s : s+4]
		c := s + 4 + 3
		closing := `</pasted_content id="` + id + `">`
		at := strings.Index(e[c-1:], "\n"+closing)
		if at < 0 {
			break
		}
		t := c - 1 + at + 1
		l := a
		for range 2 {
			if l > n && e[l-1] == '\n' {
				l--
			}
		}
		out.WriteString(e[n:l])
		if t-1 >= c {
			out.WriteString(e[c : t-1])
		}
		n = t + len(closing)
		for range 2 {
			if n < len(e) && e[n] == '\n' {
				n++
			}
		}
		o = n
		found = true
	}
	if !found {
		return e, false
	}
	out.WriteString(e[n:])
	return out.String(), true
}
