package axumjson

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const maxDepth = 128

const (
	eofList         = "EOF while parsing a list"
	eofObject       = "EOF while parsing an object"
	eofString       = "EOF while parsing a string"
	eofValue        = "EOF while parsing a value"
	expectedColon   = "expected `:`"
	expectedListEnd = "expected `,` or `]`"
	expectedMapEnd  = "expected `,` or `}`"
	expectedIdent   = "expected ident"
	expectedValue   = "expected value"
	invalidEscape   = "invalid escape"
	invalidNumber   = "invalid number"
	outOfRange      = "number out of range"
	invalidCodeUnit = "invalid unicode code point"
	controlChar     = "control character (\\u0000-\\u001F) found while parsing a string"
	keyNotString    = "key must be a string"
	loneSurrogate   = "lone leading surrogate in hex escape"
	trailingComma   = "trailing comma"
	trailingChars   = "trailing characters"
	endOfHexEscape  = "unexpected end of hex escape"
	recursionLimit  = "recursion limit exceeded"
)

type jsonError struct {
	message      string
	data         bool
	line, column int
}

func (e *jsonError) String() string {
	if e.line == 0 {
		return e.message
	}
	return fmt.Sprintf("%s at line %d column %d", e.message, e.line, e.column)
}

func dataError(format string, args ...any) *jsonError {
	return &jsonError{message: fmt.Sprintf(format, args...), data: true}
}

func invalidType(unexpected, expected string) *jsonError {
	return dataError("invalid type: %s, expected %s", unexpected, expected)
}

type segment struct {
	parent *segment
	text   string
	seq    bool
	known  bool
}

func (s *segment) key(name string) *segment {
	return &segment{parent: s, text: name, known: true}
}

func (s *segment) unknown() *segment {
	return &segment{parent: s, text: "?"}
}

func (s *segment) at(index int) *segment {
	return &segment{parent: s, text: "[" + strconv.Itoa(index) + "]", seq: true, known: true}
}

func (s *segment) prefix() string {
	var segments []*segment
	known := false
	for ; s != nil; s = s.parent {
		segments = append(segments, s)
		known = known || s.known
	}
	if !known {
		return ""
	}
	var b strings.Builder
	for i := len(segments) - 1; i >= 0; i-- {
		if i < len(segments)-1 && !segments[i].seq {
			b.WriteByte('.')
		}
		b.WriteString(segments[i].text)
	}
	b.WriteString(": ")
	return b.String()
}

type decoder struct {
	s       []byte
	i       int
	depth   int
	tracked bool
	path    string
}

func newDecoder(raw []byte) *decoder { return &decoder{s: raw, depth: maxDepth} }

func (d *decoder) track(at *segment, err *jsonError) *jsonError {
	if err != nil && !d.tracked {
		d.tracked = true
		d.path = at.prefix()
	}
	return err
}

func (d *decoder) placed(message string, index int) *jsonError {
	start := bytes.LastIndexByte(d.s[:index], '\n') + 1
	return &jsonError{message: message, line: 1 + bytes.Count(d.s[:start], []byte{'\n'}), column: index - start}
}

func (d *decoder) fail(message string) *jsonError { return d.placed(message, d.i) }

func (d *decoder) failPeek(message string) *jsonError {
	return d.placed(message, min(len(d.s), d.i+1))
}

func (d *decoder) fix(err *jsonError) *jsonError {
	if err == nil || err.line != 0 {
		return err
	}
	out := d.fail(err.message)
	out.data = err.data
	return out
}

func (d *decoder) peek() (byte, bool) {
	if d.i < len(d.s) {
		return d.s[d.i], true
	}
	return 0, false
}

func (d *decoder) peekOrNull() byte {
	c, _ := d.peek()
	return c
}

func (d *decoder) digit() bool {
	c := d.peekOrNull()
	return c >= '0' && c <= '9'
}

func (d *decoder) next() (byte, bool) {
	c, ok := d.peek()
	if ok {
		d.i++
	}
	return c, ok
}

func (d *decoder) space() (byte, bool) {
	for {
		c, ok := d.peek()
		if !ok || c != ' ' && c != '\n' && c != '\t' && c != '\r' {
			return c, ok
		}
		d.i++
	}
}

func (d *decoder) ident(rest string) *jsonError {
	for i := 0; i < len(rest); i++ {
		c, ok := d.next()
		if !ok {
			return d.fail(eofValue)
		}
		if c != rest[i] {
			return d.fail(expectedIdent)
		}
	}
	return nil
}

func (d *decoder) hex4() (uint16, *jsonError) {
	if len(d.s)-d.i < 4 {
		d.i = len(d.s)
		return 0, d.fail(eofString)
	}
	var n uint16
	for _, c := range d.s[d.i : d.i+4] {
		if !isHex(c) {
			d.i += 4
			return 0, d.fail(invalidEscape)
		}
		n = n<<4 | uint16(unhex(c))
	}
	d.i += 4
	return n, nil
}

func (d *decoder) surrogateHalf(want byte) *jsonError {
	c, ok := d.peek()
	if !ok {
		return d.fail(eofString)
	}
	d.i++
	if c != want {
		return d.fail(endOfHexEscape)
	}
	return nil
}

func (d *decoder) unicodeEscape(out []byte) ([]byte, *jsonError) {
	n, err := d.hex4()
	if err != nil {
		return nil, err
	}
	if n >= 0xdc00 && n <= 0xdfff {
		return nil, d.fail(loneSurrogate)
	}
	if n < 0xd800 || n > 0xdbff {
		return utf8.AppendRune(out, rune(n)), nil
	}
	if err := d.surrogateHalf('\\'); err != nil {
		return nil, err
	}
	if err := d.surrogateHalf('u'); err != nil {
		return nil, err
	}
	low, err := d.hex4()
	if err != nil {
		return nil, err
	}
	if low < 0xdc00 || low > 0xdfff {
		return nil, d.fail(loneSurrogate)
	}
	return utf8.AppendRune(out, (rune(n)-0xd800)<<10|(rune(low)-0xdc00)+0x10000), nil
}

var simpleEscapes = map[byte]byte{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}

func (d *decoder) escape(out []byte) ([]byte, *jsonError) {
	c, ok := d.next()
	if !ok {
		return nil, d.fail(eofString)
	}
	if c == 'u' {
		return d.unicodeEscape(out)
	}
	if plain, ok := simpleEscapes[c]; ok {
		return append(out, plain), nil
	}
	return nil, d.fail(invalidEscape)
}

func (d *decoder) text() (string, *jsonError) {
	d.i++
	var out []byte
	for {
		start := d.i
		for d.i < len(d.s) && d.s[d.i] != '"' && d.s[d.i] != '\\' && d.s[d.i] >= 0x20 {
			d.i++
		}
		if d.i == len(d.s) {
			return "", d.fail(eofString)
		}
		out = append(out, d.s[start:d.i]...)
		c := d.s[d.i]
		d.i++
		switch c {
		case '"':
			if !utf8.Valid(out) {
				return "", d.fail(invalidCodeUnit)
			}
			return string(out), nil
		case '\\':
			var err *jsonError
			if out, err = d.escape(out); err != nil {
				return "", err
			}
		default:
			return "", d.fail(controlChar)
		}
	}
}

func (d *decoder) skipText() *jsonError {
	d.i++
	for {
		for d.i < len(d.s) && d.s[d.i] != '"' && d.s[d.i] != '\\' && d.s[d.i] >= 0x20 {
			d.i++
		}
		if d.i == len(d.s) {
			return d.fail(eofString)
		}
		switch d.s[d.i] {
		case '"':
			d.i++
			return nil
		case '\\':
			d.i++
			if err := d.skipEscape(); err != nil {
				return err
			}
		default:
			return d.fail(controlChar)
		}
	}
}

func (d *decoder) skipEscape() *jsonError {
	c, ok := d.next()
	if !ok {
		return d.fail(eofString)
	}
	if c == 'u' {
		_, err := d.hex4()
		return err
	}
	if _, ok := simpleEscapes[c]; !ok {
		return d.fail(invalidEscape)
	}
	return nil
}

type number struct {
	kind     byte
	unsigned uint64
	signed   int64
	float    float64
}

func (n number) unexpected() string {
	switch n.kind {
	case 'u':
		return "integer `" + strconv.FormatUint(n.unsigned, 10) + "`"
	case 'i':
		return "integer `" + strconv.FormatInt(n.signed, 10) + "`"
	}
	shown, err := serdejson.MarshalString(n.float)
	if err != nil {
		shown = strconv.FormatFloat(n.float, 'g', -1, 64)
	}
	return "floating point `" + shown + "`"
}

func (d *decoder) exponent(zero bool) *jsonError {
	d.i++
	positive := true
	if c := d.peekOrNull(); c == '+' || c == '-' {
		positive = c == '+'
		d.i++
	}
	c, ok := d.next()
	if !ok {
		return d.fail(eofValue)
	}
	if c < '0' || c > '9' {
		return d.fail(invalidNumber)
	}
	exp := int64(c - '0')
	for d.digit() {
		exp = exp*10 + int64(d.s[d.i]-'0')
		d.i++
		if exp > math.MaxInt32 {
			if !zero && positive {
				return d.fail(outOfRange)
			}
			for d.digit() {
				d.i++
			}
			return nil
		}
	}
	return nil
}

func (d *decoder) number() (number, *jsonError) {
	start := d.i
	negative := d.s[d.i] == '-'
	if negative {
		d.i++
	}
	digits := d.i
	c, ok := d.next()
	switch {
	case !ok:
		return number{}, d.fail(eofValue)
	case c < '0' || c > '9':
		return number{}, d.fail(invalidNumber)
	case c == '0' && d.digit():
		return number{}, d.failPeek(invalidNumber)
	}
	for d.digit() {
		d.i++
	}
	whole := string(d.s[digits:d.i])
	float := false
	if d.peekOrNull() == '.' {
		float = true
		d.i++
		fraction := d.i
		for d.digit() {
			d.i++
		}
		if d.i == fraction {
			if _, ok := d.peek(); ok {
				return number{}, d.failPeek(invalidNumber)
			}
			return number{}, d.failPeek(eofValue)
		}
	}
	if c := d.peekOrNull(); c == 'e' || c == 'E' {
		float = true
		if err := d.exponent(!bytes.ContainsAny(d.s[digits:d.i], "123456789")); err != nil {
			return number{}, err
		}
	}
	if !float {
		if n, err := strconv.ParseUint(whole, 10, 64); err == nil {
			switch {
			case !negative:
				return number{kind: 'u', unsigned: n}, nil
			case n != 0 && n <= 1<<63:
				return number{kind: 'i', signed: -int64(n)}, nil
			}
			return number{kind: 'f', float: math.Copysign(float64(n), -1)}, nil
		}
	}
	f, err := serdejson.ParseFloat(string(d.s[start:d.i]))
	if err != nil {
		return number{}, d.fail(outOfRange)
	}
	return number{kind: 'f', float: f}, nil
}

func (d *decoder) skipNumber() *jsonError {
	if d.s[d.i] == '-' {
		d.i++
	}
	c, _ := d.next()
	if c < '0' || c > '9' {
		return d.fail(invalidNumber)
	}
	if c == '0' && d.digit() {
		return d.failPeek(invalidNumber)
	}
	for d.digit() {
		d.i++
	}
	if d.peekOrNull() == '.' {
		d.i++
		if !d.digit() {
			return d.failPeek(invalidNumber)
		}
		for d.digit() {
			d.i++
		}
	}
	if c := d.peekOrNull(); c == 'e' || c == 'E' {
		d.i++
		if c := d.peekOrNull(); c == '+' || c == '-' {
			d.i++
		}
		if c, _ := d.next(); c < '0' || c > '9' {
			return d.fail(invalidNumber)
		}
		for d.digit() {
			d.i++
		}
	}
	return nil
}

func (d *decoder) skipScalar(c byte) *jsonError {
	switch {
	case c == 'n':
		d.i++
		return d.ident("ull")
	case c == 't':
		d.i++
		return d.ident("rue")
	case c == 'f':
		d.i++
		return d.ident("alse")
	case c == '-' || c >= '0' && c <= '9':
		return d.skipNumber()
	case c == '"':
		return d.skipText()
	}
	return d.failPeek(expectedValue)
}

func (d *decoder) skipKey() *jsonError {
	switch c, ok := d.space(); {
	case !ok:
		return d.failPeek(eofObject)
	case c != '"':
		return d.failPeek(keyNotString)
	}
	if err := d.skipText(); err != nil {
		return err
	}
	return d.colon()
}

func (d *decoder) skipValue() *jsonError {
	var open []byte
	for {
		c, ok := d.space()
		if !ok {
			return d.failPeek(eofValue)
		}
		comma := true
		if c == '[' || c == '{' {
			d.i++
			open = append(open, c)
			comma = false
		} else if err := d.skipScalar(c); err != nil {
			return err
		}
		for {
			if len(open) == 0 {
				return nil
			}
			list := open[len(open)-1] == '['
			c, ok := d.space()
			if !ok {
				if list {
					return d.failPeek(eofList)
				}
				return d.failPeek(eofObject)
			}
			if comma && c == ',' {
				d.i++
				break
			}
			if list && c == ']' || !list && c == '}' {
				d.i++
				open = open[:len(open)-1]
				comma = true
				continue
			}
			if !comma {
				break
			}
			if list {
				return d.failPeek(expectedListEnd)
			}
			return d.failPeek(expectedMapEnd)
		}
		if open[len(open)-1] == '{' {
			if err := d.skipKey(); err != nil {
				return err
			}
		}
	}
}

func (d *decoder) colon() *jsonError {
	switch c, ok := d.space(); {
	case !ok:
		return d.failPeek(eofObject)
	case c != ':':
		return d.failPeek(expectedColon)
	}
	d.i++
	return nil
}

func (d *decoder) endSeq() *jsonError {
	c, ok := d.space()
	switch {
	case !ok:
		return d.failPeek(eofList)
	case c == ']':
		d.i++
		return nil
	case c == ',':
		d.i++
		if c, ok := d.space(); ok && c == ']' {
			return d.failPeek(trailingComma)
		}
	}
	return d.failPeek(trailingChars)
}

func (d *decoder) endMap() *jsonError {
	c, ok := d.space()
	switch {
	case !ok:
		return d.failPeek(eofObject)
	case c == '}':
		d.i++
		return nil
	case c == ',':
		return d.failPeek(trailingComma)
	}
	return d.failPeek(trailingChars)
}

func (d *decoder) nested(visit, end func() *jsonError) *jsonError {
	d.depth--
	if d.depth == 0 {
		return d.failPeek(recursionLimit)
	}
	d.i++
	err := visit()
	d.depth++
	if late := end(); err == nil {
		err = late
	}
	return d.fix(err)
}

func (d *decoder) hasElement(first bool) (bool, *jsonError) {
	c, ok := d.space()
	switch {
	case !ok:
		return false, d.failPeek(eofList)
	case c == ']':
		return false, nil
	case first:
		return true, nil
	case c != ',':
		return false, d.failPeek(expectedListEnd)
	}
	d.i++
	switch c, ok := d.space(); {
	case !ok:
		return false, d.failPeek(eofValue)
	case c == ']':
		return false, d.failPeek(trailingComma)
	}
	return true, nil
}

func (d *decoder) elements(at *segment, visit func(at *segment, index int) *jsonError) *jsonError {
	for index := 0; ; index++ {
		more, err := d.hasElement(index == 0)
		if err != nil || !more {
			return err
		}
		if err := visit(at.at(index), index); err != nil {
			return err
		}
	}
}

func (d *decoder) hasKey(first bool) (bool, *jsonError) {
	c, ok := d.space()
	switch {
	case !ok:
		return false, d.failPeek(eofObject)
	case c == '}':
		return false, nil
	case first && c == '"':
		return true, nil
	case first:
		return false, d.failPeek(keyNotString)
	case c != ',':
		return false, d.failPeek(expectedMapEnd)
	}
	d.i++
	switch c, ok := d.space(); {
	case !ok:
		return false, d.failPeek(eofValue)
	case c == '}':
		return false, d.failPeek(trailingComma)
	case c != '"':
		return false, d.failPeek(keyNotString)
	}
	return true, nil
}

func (d *decoder) nextKey(at *segment, first bool) (string, bool, *jsonError) {
	more, err := d.hasKey(first)
	if err != nil || !more {
		return "", false, d.track(at.unknown(), err)
	}
	key, err := d.text()
	return key, err == nil, d.track(at.unknown(), err)
}

func (d *decoder) entries(at *segment, visit func(at *segment, key string) *jsonError) *jsonError {
	for first := true; ; first = false {
		key, more, err := d.nextKey(at, first)
		if err != nil || !more {
			return err
		}
		if err := d.colon(); err != nil {
			return err
		}
		if err := visit(at.key(key), key); err != nil {
			return err
		}
	}
}

func (d *decoder) mismatch(expected string) *jsonError {
	c := d.peekOrNull()
	var unexpected string
	switch {
	case c == 'n' || c == 't' || c == 'f':
		if err := d.skipScalar(c); err != nil {
			return err
		}
		unexpected = map[byte]string{'n': "null", 't': "boolean `true`", 'f': "boolean `false`"}[c]
	case c == '-' || c >= '0' && c <= '9':
		n, err := d.number()
		if err != nil {
			return err
		}
		unexpected = n.unexpected()
	case c == '"':
		s, err := d.text()
		if err != nil {
			return err
		}
		unexpected = "string " + RustDebug(s)
	case c == '[':
		unexpected = "sequence"
	case c == '{':
		unexpected = "map"
	default:
		return d.failPeek(expectedValue)
	}
	return d.fix(invalidType(unexpected, expected))
}

func (d *decoder) anyValue(at *segment) *jsonError {
	c, ok := d.space()
	if !ok {
		return d.track(at, d.failPeek(eofValue))
	}
	var err *jsonError
	switch {
	case c == '"':
		_, err = d.text()
	case c == '-' || c >= '0' && c <= '9':
		_, err = d.number()
	case c == '[':
		err = d.nested(func() *jsonError {
			return d.elements(at, func(at *segment, _ int) *jsonError { return d.anyValue(at) })
		}, d.endSeq)
	case c == '{':
		err = d.nested(func() *jsonError {
			return d.entries(at, func(at *segment, _ string) *jsonError { return d.anyValue(at) })
		}, d.endMap)
	default:
		err = d.skipScalar(c)
	}
	return d.track(at, err)
}
