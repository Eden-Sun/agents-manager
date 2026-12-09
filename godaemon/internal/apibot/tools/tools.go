package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxFile        = 1024 * 1024
	maxOutput      = 16 * 1024
	maxCommand     = 64 * 1024
	maxLimitTime   = 300 * time.Second
	maxLimitOutput = 1024 * 1024
	workspaceAlias = "workspace"
	sshSlack       = 5 * time.Second
)

type Call struct {
	Name  string
	Input map[string]any
}

func (c Call) toolLabel() string {
	switch c.Name {
	case "bash", editorTool:
		return c.Name
	}
	return "other"
}

func (c Call) String() string {
	return fmt.Sprintf("tools.Call{tool=%s input_keys=%d}", c.toolLabel(), len(c.Input))
}

func (c Call) GoString() string {
	return c.String()
}

func (c Call) LogValue() slog.Value {
	return slog.GroupValue(slog.String("tool", c.toolLabel()), slog.Int("input_keys", len(c.Input)))
}

type Limits struct {
	Timeout     time.Duration
	OutputBytes int
}

func (l Limits) Validate() error {
	if l.Timeout <= 0 || l.Timeout > maxLimitTime || l.OutputBytes < 1 || l.OutputBytes > maxLimitOutput {
		return errors.New("invalid command limits")
	}
	return nil
}

func jsonInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil
}

const maxExactFloatInt = 1 << 53

func jsonUint(v any) (uint64, bool) {
	switch n := v.(type) {
	case json.Number:
		u, err := strconv.ParseUint(string(n), 10, 64)
		return u, err == nil
	case float64:
		if n < 0 || n > maxExactFloatInt || n != math.Trunc(n) {
			return 0, false
		}
		return uint64(n), true
	}
	return 0, false
}

func rustLines(s string) []string {
	var out []string
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, strings.TrimSuffix(s[:i], "\r"))
		s = s[i+1:]
	}
	return out
}

func utf8Step(b []byte) (int, bool) {
	first := b[0]
	if first < 0x80 {
		return 1, true
	}
	need := 0
	lo, hi := byte(0x80), byte(0xBF)
	switch {
	case first >= 0xC2 && first <= 0xDF:
		need = 2
	case first == 0xE0:
		need, lo = 3, 0xA0
	case first >= 0xE1 && first <= 0xEC, first == 0xEE, first == 0xEF:
		need = 3
	case first == 0xED:
		need, hi = 3, 0x9F
	case first == 0xF0:
		need, lo = 4, 0x90
	case first >= 0xF1 && first <= 0xF3:
		need = 4
	case first == 0xF4:
		need, hi = 4, 0x8F
	default:
		return 1, false
	}
	for k := 1; k < need; k++ {
		if k >= len(b) {
			return k, false
		}
		l, h := byte(0x80), byte(0xBF)
		if k == 1 {
			l, h = lo, hi
		}
		if b[k] < l || b[k] > h {
			return k, false
		}
	}
	return need, true
}

func lossyUTF8(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for i := 0; i < len(b); {
		size, ok := utf8Step(b[i:])
		if ok {
			sb.Write(b[i : i+size])
		} else {
			sb.WriteString("�")
		}
		i += size
	}
	return sb.String()
}

func truncateAt(body string, limit int) string {
	if len(body) <= limit {
		return body
	}
	cut := limit
	for !utf8.RuneStart(body[cut]) {
		cut--
	}
	return body[:cut]
}
