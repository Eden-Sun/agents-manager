package admin

import "strings"

func rustFormat(tpl string, args map[string]string) string {
	var b strings.Builder
	b.Grow(len(tpl))
	for i := 0; i < len(tpl); i++ {
		c := tpl[i]
		switch {
		case c == '{' && i+1 < len(tpl) && tpl[i+1] == '{':
			b.WriteByte('{')
			i++
		case c == '}' && i+1 < len(tpl) && tpl[i+1] == '}':
			b.WriteByte('}')
			i++
		case c == '{':
			end := strings.IndexByte(tpl[i:], '}')
			if end < 0 {
				panic("rustFormat: unterminated placeholder")
			}
			name := tpl[i+1 : i+end]
			v, ok := args[name]
			if !ok {
				panic("rustFormat: missing argument " + name)
			}
			b.WriteString(v)
			i += end
		case c == '}':
			panic("rustFormat: stray closing brace")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
