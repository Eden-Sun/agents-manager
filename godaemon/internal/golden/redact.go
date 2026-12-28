package golden

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const Redacted = "[REDACTED]"

type Record struct {
	Seq        uint64            `json:"seq"`
	Kind       string            `json:"kind"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Query      *string           `json:"query"`
	ReqHeaders map[string]string `json:"req_headers"`
	ReqBody    any               `json:"req_body"`
	Status     int               `json:"status"`
	ResHeaders map[string]string `json:"res_headers"`
	ResBody    any               `json:"res_body"`
}

type Normalizer struct {
	redactContent bool
	ulids         map[string]string
	timestamps    map[string]string
	epochs        map[int64]string
}

func NewNormalizer(redactContent bool) *Normalizer {
	return &Normalizer{
		redactContent: redactContent,
		ulids:         make(map[string]string),
		timestamps:    make(map[string]string),
		epochs:        make(map[int64]string),
	}
}

func (n *Normalizer) ulid(raw string) string {
	if existing, ok := n.ulids[raw]; ok {
		return existing
	}
	next := fmt.Sprintf("<ULID_%d>", len(n.ulids)+1)
	n.ulids[raw] = next
	return next
}

func (n *Normalizer) timestamp(raw string) string {
	if existing, ok := n.timestamps[raw]; ok {
		return existing
	}
	next := fmt.Sprintf("<TS_%d>", len(n.timestamps)+1)
	n.timestamps[raw] = next
	return next
}

func (n *Normalizer) epoch(raw int64) string {
	if existing, ok := n.epochs[raw]; ok {
		return existing
	}
	next := fmt.Sprintf("<EPOCH_%d>", len(n.epochs)+1)
	n.epochs[raw] = next
	return next
}

func IsSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	return lower == "authorization" ||
		lower == "cookie" ||
		lower == "set-cookie" ||
		strings.Contains(lower, "token") ||
		strings.Contains(lower, "secret") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "key")
}

func IsContentKey(key string) bool {
	switch strings.ToLower(key) {
	case "content", "prompt", "prompt_text", "text", "body", "message", "summary", "transcript", "reply", "last_message":
		return true
	default:
		return false
	}
}

func IsEpochKey(key string) bool {
	lower := strings.ToLower(key)
	if strings.HasSuffix(lower, "_at") {
		return true
	}
	switch lower {
	case "timestamp", "modified", "landed", "created", "updated", "expires_at", "resets_at":
		return true
	default:
		return false
	}
}

func sha256Prefix(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func ContentDigest(s string) string {
	return fmt.Sprintf("<redacted:len=%d:sha256=%s>", len(s), sha256Prefix([]byte(s)))
}

func DecodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func (n *Normalizer) RedactBody(data []byte) any {
	if len(data) == 0 {
		return nil
	}
	if v, err := DecodeJSON(data); err == nil {
		return n.RedactValue(v)
	}
	s := string(data)
	if n.redactContent {
		return ContentDigest(s)
	}
	return n.NormalizeString(s)
}

func (n *Normalizer) RedactValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(x))
		for _, k := range keys {
			val := x[k]
			if IsSensitiveKey(k) {
				out[k] = Redacted
				continue
			}
			if n.redactContent && IsContentKey(k) {
				if s, ok := val.(string); ok {
					if isAlreadyRedactedContent(s) {
						out[k] = s
					} else {
						out[k] = ContentDigest(s)
					}
					continue
				}
			}
			if IsEpochKey(k) {
				if ep, ok := asInt64(val); ok && ep >= 1_500_000_000 {
					out[k] = n.epoch(ep)
					continue
				}
			}
			out[k] = n.RedactValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = n.RedactValue(item)
		}
		return out
	case string:
		return n.NormalizeString(x)
	default:
		return v
	}
}

func isAlreadyRedactedContent(s string) bool {
	return strings.HasPrefix(s, "<redacted:len=") && strings.HasSuffix(s, ">")
}

func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		i, err := x.Int64()
		return i, err == nil
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		if float64(int64(x)) == x {
			return int64(x), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func (n *Normalizer) NormalizeString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if pl, ok := matchPlaceholder(s, i, "<ULID_"); ok {
			b.WriteString(n.ulid(s[i : i+pl]))
			i += pl
			continue
		}
		if pl, ok := matchPlaceholder(s, i, "<TS_"); ok {
			b.WriteString(n.timestamp(s[i : i+pl]))
			i += pl
			continue
		}
		if pl, ok := matchPlaceholder(s, i, "<EPOCH_"); ok {
			raw := s[i+len("<EPOCH_") : i+pl-1]
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
				b.WriteString(n.epoch(-id))
				i += pl
				continue
			}
		}
		if tl := matchRFC3339(s, i); tl > 0 {
			b.WriteString(n.timestamp(s[i : i+tl]))
			i += tl
			continue
		}
		if isULIDAt(s, i) {
			b.WriteString(n.ulid(s[i : i+26]))
			i += 26
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func matchPlaceholder(s string, i int, prefix string) (int, bool) {
	if !strings.HasPrefix(s[i:], prefix) {
		return 0, false
	}
	pos := i + len(prefix)
	start := pos
	for pos < len(s) && s[pos] >= '0' && s[pos] <= '9' {
		pos++
	}
	if pos == start || pos >= len(s) || s[pos] != '>' {
		return 0, false
	}
	return pos - i + 1, true
}

func isASCIIAlnum(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isCrockfordUpper(c byte) bool {
	return (c >= '0' && c <= '9') ||
		(c >= 'A' && c <= 'H') ||
		(c >= 'J' && c <= 'K') ||
		(c >= 'M' && c <= 'N') ||
		(c >= 'P' && c <= 'T') ||
		(c >= 'V' && c <= 'Z')
}

func isULIDAt(s string, i int) bool {
	if i+26 > len(s) {
		return false
	}
	if i > 0 && isASCIIAlnum(s[i-1]) {
		return false
	}
	if i+26 < len(s) && isASCIIAlnum(s[i+26]) {
		return false
	}
	if s[i] < '0' || s[i] > '7' {
		return false
	}
	hasAlpha := false
	hasDigit := false
	for j := i; j < i+26; j++ {
		c := s[j]
		if !isCrockfordUpper(c) {
			return false
		}
		if c >= 'A' && c <= 'Z' {
			hasAlpha = true
		} else {
			hasDigit = true
		}
	}
	return hasAlpha && hasDigit
}

func matchRFC3339(s string, i int) int {
	if i+20 > len(s) {
		return 0
	}
	if i > 0 && isASCIIAlnum(s[i-1]) {
		return 0
	}
	d := func(off int) bool { return isASCIIDigit(s[i+off]) }
	if !(d(0) && d(1) && d(2) && d(3) &&
		s[i+4] == '-' &&
		d(5) && d(6) &&
		s[i+7] == '-' &&
		d(8) && d(9) &&
		(s[i+10] == 'T' || s[i+10] == 't') &&
		d(11) && d(12) &&
		s[i+13] == ':' &&
		d(14) && d(15) &&
		s[i+16] == ':' &&
		d(17) && d(18)) {
		return 0
	}
	pos := i + 19
	if pos < len(s) && s[pos] == '.' {
		pos++
		start := pos
		for pos < len(s) && isASCIIDigit(s[pos]) {
			pos++
		}
		if pos == start {
			return 0
		}
	}
	if pos >= len(s) {
		return 0
	}
	if s[pos] == 'Z' || s[pos] == 'z' {
		pos++
	} else if (s[pos] == '+' || s[pos] == '-') && pos+6 <= len(s) {
		if isASCIIDigit(s[pos+1]) &&
			isASCIIDigit(s[pos+2]) &&
			s[pos+3] == ':' &&
			isASCIIDigit(s[pos+4]) &&
			isASCIIDigit(s[pos+5]) {
			pos += 6
		} else {
			return 0
		}
	} else {
		return 0
	}
	if pos < len(s) && isASCIIAlnum(s[pos]) {
		return 0
	}
	return pos - i
}
