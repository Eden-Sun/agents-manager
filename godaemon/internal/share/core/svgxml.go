package core

import (
	"bytes"
	"fmt"
	"strconv"
)

const (
	svgMsgTagNotClosed        = "syntax error: tag not closed: `>` not found before end of input"
	svgMsgSingleQuoteOpen     = "syntax error: attribute value not closed: `'` not found before end of input"
	svgMsgDoubleQuoteOpen     = "syntax error: attribute value not closed: `\"` not found before end of input"
	svgMsgBangMissed          = "syntax error: unknown or missed symbol in markup"
	svgMsgPINotClosed         = "syntax error: processing instruction not closed: `?>` not found before end of input"
	svgMsgXMLDeclNotClosed    = "syntax error: XML declaration not closed: `?>` not found before end of input"
	svgMsgCommentNotClosed    = "syntax error: comment not closed: `-->` not found before end of input"
	svgMsgCDataNotClosed      = "syntax error: CDATA not closed: `]]>` not found before end of input"
	svgMsgDoctypeNotClosed    = "syntax error: DOCTYPE not closed: `>` not found before end of input"
	svgMsgRefNotClosed        = "ill-formed document: entity or character reference not closed: `;` not found before end of input"
	svgMsgNoDoctypeName       = "ill-formed document: `<!DOCTYPE>` declaration does not contain a name of a document type"
	svgMsgEqOrSpace           = "attribute key must be directly followed by `=` or space"
	svgMsgValueAfterEq        = "`=` must be followed by an attribute value"
	svgMsgQuotedValue         = "attribute value must be enclosed in `\"` or `'`"
	svgMsgMissingCloseQuote   = "missing closing quote `%c` in attribute value"
	svgMsgDuplicatedAttribute = "duplicated attribute, previous declaration at position %d"
)

type svgXMLError struct {
	pos int
	msg string
}

type svgOpen struct {
	name []byte
	at   int
}

type svgKind uint8

const (
	svgEOF svgKind = iota
	svgText
	svgRef
	svgStart
	svgEmpty
	svgEnd
	svgDocType
	svgOther
)

type svgEvent struct {
	kind  svgKind
	at    int
	depth int
	text  []byte
	name  []byte
	buf   []byte
	nl    int
}

type svgScanner struct {
	src  []byte
	off  int
	open []svgOpen
}

func (s *svgScanner) fail(pos int, msg string) (svgEvent, *svgXMLError) {
	return svgEvent{}, &svgXMLError{pos: pos, msg: msg}
}

func (s *svgScanner) next() (svgEvent, *svgXMLError) {
	at := s.off
	if at >= len(s.src) {
		return svgEvent{kind: svgEOF, at: at, depth: len(s.open)}, nil
	}
	switch s.src[at] {
	case '<':
		return s.markup()
	case '&':
		return s.ref()
	}
	rest := s.src[at:]
	n := len(rest)
	if i := bytes.IndexAny(rest, "<&"); i >= 0 {
		n = i
	}
	s.off = at + n
	return svgEvent{kind: svgText, at: at, depth: len(s.open), text: rest[:n]}, nil
}

func (s *svgScanner) ref() (svgEvent, *svgXMLError) {
	at := s.off
	rest := s.src[at+1:]
	if i := bytes.IndexAny(rest, ";&<"); i >= 0 && rest[i] == ';' {
		s.off = at + i + 2
		return svgEvent{kind: svgRef, at: at, depth: len(s.open), text: rest[:i]}, nil
	}
	return s.fail(at, svgMsgRefNotClosed)
}

func (s *svgScanner) markup() (svgEvent, *svgXMLError) {
	at := s.off
	if at+1 >= len(s.src) {
		return s.fail(at, svgMsgTagNotClosed)
	}
	switch s.src[at+1] {
	case '!':
		return s.bang()
	case '/':
		return s.endTag()
	case '?':
		return s.pi()
	}
	return s.startTag()
}

func svgElementEnd(b []byte) (int, int) {
	state := 0
	for i, c := range b {
		switch {
		case c == '>' && state == 0:
			return i, state
		case c == '\'' && state == 0:
			state = 1
		case c == '"' && state == 0:
			state = 2
		case c == '\'' && state == 1, c == '"' && state == 2:
			state = 0
		}
	}
	return -1, state
}

func svgUnclosedTag(state int) string {
	switch state {
	case 1:
		return svgMsgSingleQuoteOpen
	case 2:
		return svgMsgDoubleQuoteOpen
	}
	return svgMsgTagNotClosed
}

func (s *svgScanner) startTag() (svgEvent, *svgXMLError) {
	at := s.off
	idx, state := svgElementEnd(s.src[at:])
	if idx < 0 {
		return s.fail(at, svgUnclosedTag(state))
	}
	s.off = at + idx + 1
	content := s.src[at+1 : at+idx+1]
	if bytes.HasSuffix(content, []byte("/>")) {
		buf := content[:len(content)-2]
		nl := svgNameLen(buf)
		return svgEvent{kind: svgEmpty, at: at, depth: len(s.open), name: buf[:nl], buf: buf, nl: nl}, nil
	}
	buf := content[:len(content)-1]
	nl := svgNameLen(buf)
	ev := svgEvent{kind: svgStart, at: at, depth: len(s.open), name: buf[:nl], buf: buf, nl: nl}
	s.open = append(s.open, svgOpen{name: buf[:nl], at: at})
	return ev, nil
}

func (s *svgScanner) endTag() (svgEvent, *svgXMLError) {
	at := s.off
	idx, state := svgElementEnd(s.src[at:])
	if idx < 0 {
		return s.fail(at, svgUnclosedTag(state))
	}
	s.off = at + idx + 1
	name := s.src[at+2 : at+idx]
	if trimmed := bytes.TrimRight(name, " \t\r\n"); len(trimmed) > 0 {
		name = trimmed
	}
	if len(s.open) == 0 {
		return s.fail(at, fmt.Sprintf("ill-formed document: close tag `</%s>` does not match any open tag", name))
	}
	top := s.open[len(s.open)-1]
	s.open = s.open[:len(s.open)-1]
	if !bytes.Equal(name, top.name) {
		return s.fail(at, fmt.Sprintf("ill-formed document: expected `</%s>`, but `</%s>` was found", top.name, name))
	}
	return svgEvent{kind: svgEnd, at: at, depth: len(s.open)}, nil
}

func (s *svgScanner) pi() (svgEvent, *svgXMLError) {
	at := s.off
	rest := s.src[at:]
	idx := -1
	for i := 1; i < len(rest); i++ {
		if rest[i] == '>' && rest[i-1] == '?' {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.off = len(s.src)
		if svgIsXMLDeclStart(rest) {
			return s.fail(at, svgMsgXMLDeclNotClosed)
		}
		return s.fail(at, svgMsgPINotClosed)
	}
	s.off = at + idx + 1
	if idx+1 <= 3 {
		return s.fail(at, svgMsgPINotClosed)
	}
	return svgEvent{kind: svgOther, at: at, depth: len(s.open)}, nil
}

func svgIsXMLDeclStart(rest []byte) bool {
	if !bytes.HasPrefix(rest, []byte("<?xml")) {
		return false
	}
	if len(rest) == 5 {
		return true
	}
	return qxIsWS(rest[5]) || rest[5] == '?'
}

func (s *svgScanner) bang() (svgEvent, *svgXMLError) {
	at := s.off
	rest := s.src[at:]
	if len(rest) < 3 {
		return s.fail(at, svgMsgBangMissed)
	}
	kind := rest[2]
	var end int
	var unclosed string
	switch kind {
	case '-':
		end, unclosed = svgCommentEnd(rest), svgMsgCommentNotClosed
	case '[':
		end, unclosed = svgCDataEnd(rest), svgMsgCDataNotClosed
	case 'D', 'd':
		end, unclosed = svgDoctypeEnd(rest), svgMsgDoctypeNotClosed
	default:
		return s.fail(at, svgMsgBangMissed)
	}
	if end < 0 {
		s.off = len(s.src)
		return s.fail(at, unclosed)
	}
	buf := rest[:end+1]
	s.off = at + end + 1
	switch kind {
	case '-':
		if bytes.HasPrefix(buf, []byte("<!--")) {
			return svgEvent{kind: svgOther, at: at, depth: len(s.open)}, nil
		}
		return s.fail(at, svgMsgCommentNotClosed)
	case '[':
		if bytes.HasPrefix(buf, []byte("<![CDATA[")) {
			return svgEvent{kind: svgOther, at: at, depth: len(s.open)}, nil
		}
		return s.fail(at, svgMsgCDataNotClosed)
	}
	if !svgHasPrefixFold(buf, "<!DOCTYPE") {
		return s.fail(at, svgMsgDoctypeNotClosed)
	}
	if svgIndexNonWS(buf[9:end], 0) < 0 {
		return s.fail(at+end, svgMsgNoDoctypeName)
	}
	return svgEvent{kind: svgDocType, at: at, depth: len(s.open)}, nil
}

func svgHasPrefixFold(b []byte, prefix string) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if svgASCIILower(b[i]) != svgASCIILower(prefix[i]) {
			return false
		}
	}
	return true
}

func svgASCIILower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func svgCommentEnd(rest []byte) int {
	for i := 6; i < len(rest); i++ {
		if rest[i] == '>' && rest[i-1] == '-' && rest[i-2] == '-' {
			return i
		}
	}
	return -1
}

func svgCDataEnd(rest []byte) int {
	for i := 2; i < len(rest); i++ {
		if rest[i] == '>' && rest[i-1] == ']' && rest[i-2] == ']' {
			return i
		}
	}
	return -1
}

const (
	dtdBefore = iota
	dtdInside
	dtdAfter
	dtdComment
	dtdPI
	dtdElement
	dtdQuoted
)

type dtdState struct {
	kind  int
	quote byte
}

func svgDoctypeEnd(chunk []byte) int {
	st := dtdState{}
	cur := chunk
	base := 0
	for len(cur) > 0 {
		switch st.kind {
		case dtdBefore:
			if st.quote != 0 {
				i := bytes.IndexByte(cur, st.quote)
				if i < 0 {
					return -1
				}
				st.quote = 0
				cur = cur[i+1:]
				base += i + 1
				continue
			}
			i := bytes.IndexAny(cur, "'\"[>")
			if i < 0 {
				return -1
			}
			switch cur[i] {
			case '\'', '"':
				st.quote = cur[i]
			case '[':
				st.kind = dtdInside
			case '>':
				return base + i
			}
			cur = cur[i+1:]
			base += i + 1
		case dtdInside:
			i := bytes.IndexAny(cur, "]<")
			if i < 0 {
				return -1
			}
			if cur[i] == ']' {
				st.kind = dtdAfter
				cur = cur[i+1:]
				base += i + 1
				continue
			}
			skip, next, ok := svgDTDMarkup(cur[i+1:])
			if !ok {
				return -1
			}
			st = next
			cur = cur[i+1+skip:]
			base += i + 1 + skip
		case dtdAfter:
			i := bytes.IndexByte(cur, '>')
			if i < 0 {
				return -1
			}
			return base + i
		case dtdComment:
			i := svgDTDCommentEnd(cur)
			if i < 0 {
				return -1
			}
			st.kind = dtdInside
			cur = cur[i:]
			base += i
		case dtdPI:
			i := -1
			for j := 1; j < len(cur); j++ {
				if cur[j] == '>' && cur[j-1] == '?' {
					i = j
					break
				}
			}
			if i < 0 {
				return -1
			}
			st.kind = dtdInside
			cur = cur[i:]
			base += i
		case dtdElement:
			i := bytes.IndexByte(cur, '>')
			if i < 0 {
				return -1
			}
			st.kind = dtdInside
			cur = cur[i+1:]
			base += i + 1
		case dtdQuoted:
			i, _ := svgElementEnd(cur)
			if i < 0 {
				return -1
			}
			st.kind = dtdInside
			cur = cur[i:]
			base += i
		}
	}
	return -1
}

func svgDTDMarkup(markup []byte) (int, dtdState, bool) {
	switch {
	case bytes.HasPrefix(markup, []byte("?")):
		return 1, dtdState{kind: dtdPI}, true
	case bytes.HasPrefix(markup, []byte("!--")):
		return 3, dtdState{kind: dtdComment}, true
	case bytes.HasPrefix(markup, []byte("!ELEMENT")):
		return 8, dtdState{kind: dtdElement}, true
	case bytes.HasPrefix(markup, []byte("!ENTITY")):
		return 7, dtdState{kind: dtdQuoted}, true
	case bytes.HasPrefix(markup, []byte("!ATTLIST")):
		return 8, dtdState{kind: dtdQuoted}, true
	case bytes.HasPrefix(markup, []byte("!NOTATION")):
		return 9, dtdState{kind: dtdQuoted}, true
	}
	i := bytes.IndexByte(markup, '>')
	if i < 0 {
		return 0, dtdState{}, false
	}
	return i + 1, dtdState{kind: dtdInside}, true
}

func svgDTDCommentEnd(cur []byte) int {
	for i := 2; i < len(cur); i++ {
		if cur[i] == '>' && cur[i-1] == '-' && cur[i-2] == '-' {
			return i + 1
		}
	}
	return -1
}

func svgNameLen(b []byte) int {
	for i, c := range b {
		if qxIsWS(c) {
			return i
		}
	}
	return len(b)
}

func qxIsWS(c byte) bool {
	return c == ' ' || c == '\r' || c == '\n' || c == '\t'
}

func svgIsASCIIWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

func svgIndexNonWS(b []byte, from int) int {
	for i := from; i < len(b); i++ {
		if !qxIsWS(b[i]) {
			return i
		}
	}
	return -1
}

func svgAttrFirstError(buf []byte, pos int) (string, bool) {
	n := len(buf)
	var keys [][]byte
	var starts []int
	i := pos
	for {
		s := svgIndexNonWS(buf, i)
		if s < 0 {
			return "", false
		}
		e := -1
		for j := s + 1; j < n; j++ {
			if buf[j] == '=' || qxIsWS(buf[j]) {
				e = j
				break
			}
		}
		if e < 0 {
			return fmt.Sprintf("position %d: %s", n, svgMsgEqOrSpace), true
		}
		keyEnd, offset := e, e
		if buf[e] != '=' {
			o := svgIndexNonWS(buf, e+1)
			if o < 0 {
				return fmt.Sprintf("position %d: %s", n, svgMsgEqOrSpace), true
			}
			if buf[o] != '=' {
				return fmt.Sprintf("position %d: %s", o, svgMsgEqOrSpace), true
			}
			offset = o
		}
		key := buf[s:keyEnd]
		for k, prev := range keys {
			if bytes.Equal(prev, key) {
				return fmt.Sprintf("position %d: "+svgMsgDuplicatedAttribute, s, starts[k]), true
			}
		}
		keys = append(keys, key)
		starts = append(starts, s)
		v := svgIndexNonWS(buf, offset+1)
		if v < 0 {
			return fmt.Sprintf("position %d: %s", n, svgMsgValueAfterEq), true
		}
		q := buf[v]
		if q != '"' && q != '\'' {
			return fmt.Sprintf("position %d: %s", v, svgMsgQuotedValue), true
		}
		c := bytes.IndexByte(buf[v+1:], q)
		if c < 0 {
			return fmt.Sprintf("position %d: "+svgMsgMissingCloseQuote, n, q), true
		}
		i = v + 1 + c + 1
	}
}

func svgBadAttrs(raw []byte, checkEntities bool) (int, string, bool) {
	for i := 0; i < len(raw); {
		if raw[i] != '"' && raw[i] != '\'' {
			i++
			continue
		}
		c := bytes.IndexByte(raw[i+1:], raw[i])
		if c < 0 {
			return 0, "", false
		}
		closeAt := i + 1 + c
		value := raw[i+1 : closeAt]
		if p := bytes.IndexByte(value, '<'); p >= 0 {
			return i + 1 + p, "屬性值裡不能有 `<`", true
		}
		if p, ok := svgBadEntity(value, checkEntities); ok {
			return i + 1 + p, "屬性值裡的 `&` 不是合法的實體（要寫成 `&amp;`）", true
		}
		if closeAt+1 < len(raw) {
			if n := raw[closeAt+1]; !(svgIsASCIIWS(n) || n == '/') {
				return closeAt + 1, "屬性之間少了空格", true
			}
		}
		i = closeAt + 1
	}
	return 0, "", false
}

func svgBadEntity(s []byte, checkNamed bool) (int, bool) {
	for i := 0; i < len(s); {
		if s[i] != '&' {
			i++
			continue
		}
		rest := s[i+1:]
		end := bytes.IndexByte(rest, ';')
		if end < 0 {
			return i, true
		}
		name := rest[:end]
		ok := true
		switch {
		case len(name) > 0 && name[0] == '#':
			ok = svgValidCharRef(name)
		case checkNamed:
			switch string(name) {
			case "lt", "gt", "amp", "quot", "apos":
			default:
				ok = false
			}
		}
		if !ok || end == 0 || (checkNamed && end > 32) {
			return i, true
		}
		i += end + 2
	}
	return 0, false
}

func svgValidCharRef(name []byte) bool {
	var digits []byte
	radix := 10
	switch {
	case bytes.HasPrefix(name, []byte("#x")), bytes.HasPrefix(name, []byte("#X")):
		digits, radix = name[2:], 16
	case bytes.HasPrefix(name, []byte("#")):
		digits = name[1:]
	default:
		return false
	}
	if len(digits) == 0 {
		return false
	}
	for _, b := range digits {
		if !svgIsDigit(b, radix) {
			return false
		}
	}
	cp, err := strconv.ParseUint(string(digits), radix, 32)
	if err != nil {
		return false
	}
	return cp == 0x9 || cp == 0xA || cp == 0xD ||
		(cp >= 0x20 && cp <= 0xD7FF) ||
		(cp >= 0xE000 && cp <= 0xFFFD) ||
		(cp >= 0x10000 && cp <= 0x10FFFF)
}

func svgIsDigit(b byte, radix int) bool {
	if b >= '0' && b <= '9' {
		return true
	}
	return radix == 16 && svgASCIILower(b) >= 'a' && svgASCIILower(b) <= 'f'
}

func svgRefOK(name []byte, hasDoctype bool) bool {
	if len(name) > 0 && name[0] == '#' {
		return svgValidCharRef(name)
	}
	switch string(name) {
	case "lt", "gt", "amp", "quot", "apos":
		return true
	}
	return hasDoctype
}
