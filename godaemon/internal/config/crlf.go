package config

import "strings"

func normalizeMultilineCRLF(s string) string {
	if !strings.Contains(s, "\r\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], `"""`), strings.HasPrefix(s[i:], "'''"):
			quote := s[i]
			end := i + 3
			for end < len(s) {
				if quote == '"' && s[end] == '\\' {
					end += 2
					continue
				}
				if s[end] == quote {
					run := 1
					for end+run < len(s) && s[end+run] == quote {
						run++
					}
					end += run
					if run >= 3 {
						break
					}
					continue
				}
				end++
			}
			if end > len(s) {
				end = len(s)
			}
			b.WriteString(strings.ReplaceAll(s[i:end], "\r\n", "\n"))
			i = end
		case s[i] == '#':
			end := i
			for end < len(s) && s[end] != '\n' {
				end++
			}
			b.WriteString(s[i:end])
			i = end
		case s[i] == '"':
			end := i + 1
			for end < len(s) {
				if s[end] == '\\' {
					end += 2
					continue
				}
				if s[end] == '"' {
					end++
					break
				}
				end++
			}
			if end > len(s) {
				end = len(s)
			}
			b.WriteString(s[i:end])
			i = end
		case s[i] == '\'':
			end := i + 1
			for end < len(s) && s[end] != '\'' {
				end++
			}
			if end < len(s) {
				end++
			}
			b.WriteString(s[i:end])
			i = end
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}
