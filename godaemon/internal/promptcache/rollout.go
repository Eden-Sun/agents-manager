package promptcache

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	TailBytes     = 256 * 1024
	BackwardBytes = 32 * 1024 * 1024
)

type CodexUsage struct {
	AtMs      int64
	Input     int64
	Cached    int64
	Window    int64
	Compacted bool
}

type CodexTotalUsage struct {
	Input  int64
	Cached int64
	Output int64
}

const serdeDepthLimit = 127

func decodeObject(raw string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	if !serdeAccepts(raw) || hasLoneSurrogate(raw) {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func serdeAccepts(raw string) bool {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	depth := 0
	for {
		token, err := dec.Token()
		if err != nil {
			return err == io.EOF
		}
		switch x := token.(type) {
		case json.Delim:
			if x == '}' || x == ']' {
				depth--
			} else if depth++; depth > serdeDepthLimit {
				return false
			}
		case json.Number:
			if _, err := x.Float64(); err != nil {
				return false
			}
		}
	}
}

func escapedUnit(s string, at int) (rune, bool) {
	if at+6 > len(s) || s[at] != '\\' || s[at+1] != 'u' {
		return 0, false
	}
	n, err := strconv.ParseUint(s[at+2:at+6], 16, 32)
	return rune(n), err == nil
}

func hasLoneSurrogate(raw string) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		unit, ok := escapedUnit(raw, i)
		if !ok || !utf16.IsSurrogate(unit) {
			i++
			continue
		}
		low, ok := escapedUnit(raw, i+6)
		if !ok || utf16.DecodeRune(unit, low) == utf8.RuneError {
			return true
		}
		i += 11
	}
	return false
}

func at(v any, keys ...string) (any, bool) {
	cur := v
	for _, k := range keys {
		m, isMap := cur.(map[string]any)
		if !isMap {
			return nil, false
		}
		next, found := m[k]
		if !found {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func i64Of(v any, keys ...string) (int64, bool) {
	x, ok := at(v, keys...)
	if !ok {
		return 0, false
	}
	n, isNum := x.(json.Number)
	if !isNum || n == "-0" {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func f64Of(v any, keys ...string) (float64, bool) {
	x, ok := at(v, keys...)
	if !ok {
		return 0, false
	}
	n, isNum := x.(json.Number)
	if !isNum {
		return 0, false
	}
	f, err := serdejson.ParseFloat(n.String())
	return f, err == nil
}

func boolOf(v any, keys ...string) (bool, bool) {
	x, ok := at(v, keys...)
	if !ok {
		return false, false
	}
	b, isBool := x.(bool)
	return b, isBool
}

func strOf(v any, keys ...string) (string, bool) {
	x, ok := at(v, keys...)
	if !ok {
		return "", false
	}
	s, isStr := x.(string)
	return s, isStr
}

func i64Or0(v any, key string) int64 {
	n, _ := i64Of(v, key)
	return n
}

func validText(b []byte) string {
	return strings.ToValidUTF8(string(b), "�")
}

func ParseTokenCountWithTotal(line string) (CodexUsage, *CodexTotalUsage, bool) {
	if !strings.Contains(line, `"token_count"`) {
		return CodexUsage{}, nil, false
	}
	v, ok := decodeObject(line)
	if !ok {
		return CodexUsage{}, nil, false
	}
	if typ, ok := strOf(v, "type"); !ok || typ != "event_msg" {
		return CodexUsage{}, nil, false
	}
	if pt, ok := strOf(v, "payload", "type"); !ok || pt != "token_count" {
		return CodexUsage{}, nil, false
	}
	info, ok := at(v, "payload", "info")
	if !ok {
		return CodexUsage{}, nil, false
	}
	last, ok := at(info, "last_token_usage")
	if !ok {
		return CodexUsage{}, nil, false
	}
	input, ok := i64Of(last, "input_tokens")
	if !ok {
		return CodexUsage{}, nil, false
	}
	cached := i64Or0(last, "cached_input_tokens")
	window, ok := i64Of(info, "model_context_window")
	if !ok {
		return CodexUsage{}, nil, false
	}
	ts, ok := strOf(v, "timestamp")
	if !ok {
		return CodexUsage{}, nil, false
	}
	t, ok := rstime.ParseRFC3339(ts)
	if !ok {
		return CodexUsage{}, nil, false
	}
	usage := CodexUsage{AtMs: t.Instant.UnixMilli(), Input: input, Cached: cached, Window: window}
	if size := i64Or0(last, "total_tokens"); input == 0 && size > 0 {
		usage.Input, usage.Compacted = size, true
	}
	var total *CodexTotalUsage
	if tu, ok := at(info, "total_token_usage"); ok {
		if ti, ok := i64Of(tu, "input_tokens"); ok {
			total = &CodexTotalUsage{Input: ti, Cached: i64Or0(tu, "cached_input_tokens"), Output: i64Or0(tu, "output_tokens")}
		}
	}
	return usage, total, true
}

func ParseTokenCount(line string) (CodexUsage, bool) {
	u, _, ok := ParseTokenCountWithTotal(line)
	return u, ok
}

func LastTokenCount(text string) (CodexUsage, bool) {
	u, _, ok := LastTokenCountWithTotal(text)
	return u, ok
}

func LastTokenCountWithTotal(text string) (CodexUsage, *CodexTotalUsage, bool) {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if u, t, ok := ParseTokenCountWithTotal(strings.TrimSuffix(lines[i], "\r")); ok {
			return u, t, true
		}
	}
	return CodexUsage{}, nil, false
}

func ReadNew(ctx context.Context, files ports.LocalFS, path string, offset uint64) (string, uint64, error) {
	f, err := files.OpenFollow(ctx, path)
	if err != nil {
		return "", offset, err
	}
	defer f.Close()
	st, err := f.Stat(ctx)
	if err != nil {
		return "", offset, err
	}
	length := uint64(st.Len)
	if length < offset {
		offset = 0
	}
	if length == offset {
		return "", offset, nil
	}
	start, midLine := offset, false
	if length-offset > TailBytes {
		start, midLine = length-TailBytes, true
	}
	buf, err := f.ReadAt(ctx, int64(start), int(length-start))
	if err != nil {
		return "", offset, err
	}
	lastNL := bytes.LastIndexByte(buf, '\n')
	if lastNL < 0 {
		return "", offset, nil
	}
	end := lastNL + 1
	from := 0
	if midLine {
		from = end
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			from = i + 1
		}
	}
	if from > end {
		from = end
	}
	return validText(buf[from:end]), start + uint64(end), nil
}

func LastTokenCountWithTotalBefore(ctx context.Context, files ports.LocalFS, path string, end uint64) (CodexUsage, *CodexTotalUsage, bool) {
	f, err := files.OpenFollow(ctx, path)
	if err != nil {
		return CodexUsage{}, nil, false
	}
	defer f.Close()
	var start uint64
	if end > BackwardBytes {
		start = end - BackwardBytes
	}
	buf, err := f.ReadAt(ctx, int64(start), int(end-start))
	if err != nil {
		return CodexUsage{}, nil, false
	}
	from := 0
	if start > 0 {
		from = len(buf)
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			from = i + 1
		}
	}
	return LastTokenCountWithTotal(validText(buf[from:]))
}

func LastTokenCountBefore(ctx context.Context, files ports.LocalFS, path string, end uint64) (CodexUsage, bool) {
	u, _, ok := LastTokenCountWithTotalBefore(ctx, files, path, end)
	return u, ok
}

func ReadRolloutTokens(ctx context.Context, files ports.LocalFS, path string) (CodexTotalUsage, int64, bool) {
	text, newOffset, err := ReadNew(ctx, files, path, 0)
	if err != nil {
		return CodexTotalUsage{}, 0, false
	}
	u, t, ok := LastTokenCountWithTotal(text)
	if !ok {
		u, t, ok = LastTokenCountWithTotalBefore(ctx, files, path, newOffset)
	}
	if !ok || t == nil {
		return CodexTotalUsage{}, 0, false
	}
	return *t, u.Input, true
}
