package quota

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ExpiryPollLocal  = 55 * time.Second
	ExpiryPollRemote = 5 * time.Minute
	dayMS            = 86_400_000
	threeDaysMS      = 3 * dayMS
)

type ExpiryStage int

const (
	ExpiryThreeDays ExpiryStage = iota
	ExpiryOneDay
	ExpiryExpired
)

func (s ExpiryStage) String() string {
	switch s {
	case ExpiryThreeDays:
		return "3d"
	case ExpiryOneDay:
		return "1d"
	case ExpiryExpired:
		return "expired"
	}
	return "expired"
}

type AccountCredCache struct {
	Mtime     *string
	ExpiresAt *int64
}

func ParseRefreshTokenExpiresAt(raw string) (int64, bool) {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return 0, false
	}
	root, ok := v.(map[string]any)
	if !ok {
		return 0, false
	}
	oauth, ok := root["claudeAiOauth"].(map[string]any)
	if !ok {
		return 0, false
	}
	ms, ok := refreshExpiryNumber(oauth["refreshTokenExpiresAt"])
	if !ok || ms <= 0 {
		return 0, false
	}
	return ms, true
}

func refreshExpiryNumber(n any) (int64, bool) {
	switch x := n.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, true
		}
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return floatToI64(f), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x <= 0 {
			return 0, false
		}
		return floatToI64(x), true
	}
	return 0, false
}

func floatToI64(f float64) int64 {
	switch {
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func saturatingSub(a, b int64) int64 {
	if b > 0 && a < math.MinInt64+b {
		return math.MinInt64
	}
	if b < 0 && a > math.MaxInt64+b {
		return math.MaxInt64
	}
	return a - b
}

func ExpiryStageOf(expiresAtMS, nowMS int64) (ExpiryStage, bool) {
	rem := saturatingSub(expiresAtMS, nowMS)
	switch {
	case rem <= 0:
		return ExpiryExpired, true
	case rem < dayMS:
		return ExpiryOneDay, true
	case rem < threeDaysMS:
		return ExpiryThreeDays, true
	}
	return 0, false
}

func MergeExpiries(fromFile, detected map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(fromFile)+len(detected))
	for k, v := range fromFile {
		out[k] = v
	}
	for k, v := range detected {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	return out
}

func ExpiriesFromCache(cache map[string]AccountCredCache) map[string]int64 {
	out := map[string]int64{}
	for k, v := range cache {
		if v.ExpiresAt != nil {
			out[k] = *v.ExpiresAt
		}
	}
	return out
}

func CollectLocalAccounts(dirs map[string]string, prev map[string]AccountCredCache, force bool, mtimeOf func(dir string) (string, bool), readExpiry func(dir string) (int64, bool)) (map[string]AccountCredCache, bool) {
	next := make(map[string]AccountCredCache, len(dirs))
	changed := false
	for account, dir := range dirs {
		curMtime, hasMtime := mtimeOf(dir)
		p, havePrev := prev[account]
		unchanged := !force && havePrev && optEqual(p.Mtime, hasMtime, curMtime)
		var expires *int64
		if unchanged {
			expires = p.ExpiresAt
		} else {
			changed = true
			if hasMtime {
				if ms, ok := readExpiry(dir); ok {
					expires = &ms
				}
			}
		}
		var mt *string
		if hasMtime {
			mt = &curMtime
		}
		next[account] = AccountCredCache{Mtime: mt, ExpiresAt: expires}
	}
	for k := range prev {
		if _, ok := dirs[k]; !ok {
			changed = true
		}
	}
	return next, changed
}

func optEqual(a *string, bHas bool, b string) bool {
	if a == nil {
		return !bHas
	}
	return bHas && *a == b
}

func shQuote(s string) string {
	if s != "" && allSafeShellBytes(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func allSafeShellBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("-_./:=@+", c) >= 0:
		default:
			return false
		}
	}
	return true
}

func BuildRemoteBatchScript(dirs map[string]string, prev map[string]AccountCredCache, force bool) string {
	var b strings.Builder
	b.WriteString("set --")
	for _, account := range sortedKeys(dirs) {
		prevMt := ""
		if !force {
			if c, ok := prev[account]; ok && c.Mtime != nil {
				prevMt = *c.Mtime
			}
		}
		b.WriteString(" " + shQuote(account) + " " + shQuote(dirs[account]) + " " + shQuote(prevMt))
	}
	b.WriteString("\n")
	b.WriteString(remoteBatchBody)
	return b.String()
}

const remoteBatchBody = `if command -v python3 >/dev/null 2>&1; then
python3 - "$@" <<'PY'
import json, os, sys
args = sys.argv[1:]
for i in range(0, len(args), 3):
acc, d, prev = args[i], args[i+1], args[i+2]
path = os.path.join(d, '.credentials.json')
try:
mt = str(os.stat(path).st_mtime_ns)
except OSError:
print(f'{acc}\t\tNONE')
continue
if prev and mt == prev:
print(f'{acc}\t{mt}\tKEEP')
continue
val = ''
try:
with open(path) as f:
data = json.load(f)
v = (data.get('claudeAiOauth') or {}).get('refreshTokenExpiresAt')
if isinstance(v, (int, float)) and v > 0:
val = str(int(v))
except Exception:
pass
if val:
print(f'{acc}\t{mt}\tSET\t{val}')
else:
print(f'{acc}\t{mt}\tNONE')
PY
exit 0
fi
check_one() {
ACC="$1"
FILE="$2/.credentials.json"
PREV="$3"
if [ ! -r "$FILE" ]; then
printf '%s\t\tNONE\n' "$ACC"
return
fi
MT=$(stat -c '%Y' "$FILE" 2>/dev/null || stat -f '%m' "$FILE" 2>/dev/null || true)
if [ -n "$PREV" ] && [ "$MT" = "$PREV" ]; then
printf '%s\t%s\tKEEP\n' "$ACC" "$MT"
return
fi
VAL=""
if command -v jq >/dev/null 2>&1; then
VAL=$(jq -r '.claudeAiOauth.refreshTokenExpiresAt // empty | floor' "$FILE" 2>/dev/null || true)
fi
if [ -n "$VAL" ]; then
printf '%s\t%s\tSET\t%s\n' "$ACC" "$MT" "$VAL"
else
printf '%s\t%s\tNONE\n' "$ACC" "$MT"
fi
}
while [ $# -ge 3 ]; do
check_one "$1" "$2" "$3"
shift 3
done
`

func ParseRemoteBatchOutput(out string, dirs map[string]string, prev map[string]AccountCredCache) (map[string]AccountCredCache, bool) {
	parsed := map[string]AccountCredCache{}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed == "" {
			continue
		}
		parts := strings.Split(trimmed, "\t")
		if len(parts) < 3 {
			continue
		}
		account := parts[0]
		if _, ok := dirs[account]; !ok {
			continue
		}
		var mt *string
		if parts[1] != "" {
			s := parts[1]
			mt = &s
		}
		var expires *int64
		switch parts[2] {
		case "KEEP":
			if c, ok := prev[account]; ok {
				expires = c.ExpiresAt
			}
		case "SET":
			if len(parts) > 3 {
				if n, err := strconv.ParseInt(strings.TrimSpace(parts[3]), 10, 64); err == nil && n > 0 {
					expires = &n
				}
			}
		case "NONE":
		default:
			continue
		}
		parsed[account] = AccountCredCache{Mtime: mt, ExpiresAt: expires}
	}
	if len(parsed) != len(dirs) {
		return nil, false
	}
	return parsed, true
}
