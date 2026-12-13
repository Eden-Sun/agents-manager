package axumjson

import (
	"math"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

type Param struct {
	name     string
	required bool
	text     *string
	opt      **string
	i64      **int64
	u64      **uint64
	u32      **uint32
	flag     **bool
}

func Need(name string, dst *string) Param       { return Param{name: name, required: true, text: dst} }
func Default(name string, dst *string) Param    { return Param{name: name, text: dst} }
func Option(name string, dst **string) Param    { return Param{name: name, opt: dst} }
func OptionI64(name string, dst **int64) Param  { return Param{name: name, i64: dst} }
func OptionU64(name string, dst **uint64) Param { return Param{name: name, u64: dst} }
func OptionU32(name string, dst **uint32) Param { return Param{name: name, u32: dst} }
func OptionBool(name string, dst **bool) Param  { return Param{name: name, flag: dst} }

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

func formDecode(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '+':
			b = append(b, ' ')
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
		default:
			b = append(b, c)
		}
	}
	return utf8lossy.String(b)
}

func ParsePairs(raw string) [][2]string {
	var out [][2]string
	for seq := range strings.SplitSeq(raw, "&") {
		if seq == "" {
			continue
		}
		name, value, _ := strings.Cut(seq, "=")
		out = append(out, [2]string{formDecode(name), formDecode(value)})
	}
	return out
}

func parseI64(s string) (int64, string) {
	const invalid = "invalid digit found in string"
	if s == "" {
		return 0, "cannot parse integer from empty string"
	}
	digits, negative := s, s[0] == '-'
	if negative || s[0] == '+' {
		digits = s[1:]
	}
	if digits == "" {
		return 0, invalid
	}
	limit, overflow := int64(-math.MaxInt64), "number too large to fit in target type"
	if negative {
		limit, overflow = math.MinInt64, "number too small to fit in target type"
	}
	var n int64
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c < '0' || c > '9' {
			return 0, invalid
		}
		d := int64(c - '0')
		if n < limit/10 || n*10 < limit+d {
			return 0, overflow
		}
		n = n*10 - d
	}
	if negative {
		return n, ""
	}
	return -n, ""
}

func parseU64(s string) (uint64, string) {
	const invalid = "invalid digit found in string"
	if s == "" {
		return 0, "cannot parse integer from empty string"
	}
	digits := s
	if s[0] == '+' {
		digits = s[1:]
	}
	if digits == "" {
		return 0, invalid
	}
	var n uint64
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c < '0' || c > '9' {
			return 0, invalid
		}
		d := uint64(c - '0')
		if n > (math.MaxUint64-d)/10 {
			return 0, "number too large to fit in target type"
		}
		n = n*10 + d
	}
	return n, ""
}

func (p Param) set(v string) string {
	switch {
	case p.text != nil:
		*p.text = v
	case p.opt != nil:
		*p.opt = &v
	case p.i64 != nil:
		n, why := parseI64(v)
		if why != "" {
			return p.name + ": " + why
		}
		*p.i64 = &n
	case p.u64 != nil:
		n, why := parseU64(v)
		if why != "" {
			return p.name + ": " + why
		}
		*p.u64 = &n
	case p.u32 != nil:
		n, why := parseU64(v)
		if why == "" && n > math.MaxUint32 {
			why = "number too large to fit in target type"
		}
		if why != "" {
			return p.name + ": " + why
		}
		small := uint32(n)
		*p.u32 = &small
	case p.flag != nil:
		if v != "true" && v != "false" {
			return p.name + ": provided string was not `true` or `false`"
		}
		on := v == "true"
		*p.flag = &on
	}
	return ""
}

func decodeParams(raw string, params []Param) string {
	seen := make([]bool, len(params))
	for _, pair := range ParsePairs(raw) {
		for i, p := range params {
			if p.name != pair[0] {
				continue
			}
			if seen[i] {
				return "duplicate field `" + p.name + "`"
			}
			seen[i] = true
			if msg := p.set(pair[1]); msg != "" {
				return msg
			}
		}
	}
	for i, p := range params {
		if p.required && !seen[i] {
			return "missing field `" + p.name + "`"
		}
	}
	return ""
}
