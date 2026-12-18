package classify

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const modelAtCapacity = "模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）"

type bucketKind int

const (
	bucketUnknown bucketKind = iota
	bucketSession
	bucketWeekly
	bucketFable
	bucketModel
)

type limitBucket struct {
	kind  bucketKind
	model string
}

func limitBucketOf(lower string) limitBucket {
	switch {
	case strings.Contains(lower, "fable"):
		return limitBucket{kind: bucketFable}
	case strings.Contains(lower, "opus limit"):
		return limitBucket{kind: bucketModel, model: "opus"}
	case strings.Contains(lower, "sonnet limit"):
		return limitBucket{kind: bucketModel, model: "sonnet"}
	case strings.Contains(lower, "weekly"):
		return limitBucket{kind: bucketWeekly}
	case strings.Contains(lower, "session limit"), strings.Contains(lower, "5-hour"), strings.Contains(lower, "five-hour"),
		strings.HasPrefix(lower, "individual quota reached"):
		return limitBucket{kind: bucketSession}
	default:
		return limitBucket{kind: bucketUnknown}
	}
}

func IsQuotaLimit(body string) bool {
	return isQuotaLimitLower(asciiLower(body))
}

func isAPIError(body string) bool {
	return lowerIsAPIError(asciiLower(body))
}

func lowerIsAPIError(lower string) bool {
	banner := strings.HasPrefix(lower, "api error:") ||
		(strings.HasPrefix(lower, "api error") && (strings.Contains(lower, "retrying") || strings.Contains(lower, "attempt ") || strings.Contains(lower, "connection")))
	return banner || isQuotaLimitLower(lower)
}

func isQuotaLimitLower(lower string) bool {
	reached := strings.HasPrefix(lower, "you've reached your") && bannerSentence(lower)
	agy := agyLine(lower)
	hit := (strings.HasPrefix(lower, "you've hit your") || strings.HasPrefix(lower, "you hit your")) &&
		bannerSentence(lower) && limitBucketOf(lower).kind != bucketUnknown
	return reached || hit || agy
}

func bannerSentence(lower string) bool {
	at := strings.Index(lower, "limit")
	if at < 0 {
		return false
	}
	return bannerTail(lower[at+len("limit"):])
}

func bannerTail(after string) bool {
	tail := strings.TrimLeftFunc(after, unicode.IsSpace)
	if tail == "" {
		return true
	}
	for _, p := range []string{"·", ".", "…", "(", "resets", "try again", "upgrade"} {
		if strings.HasPrefix(tail, p) {
			return true
		}
	}
	return false
}

func agyLine(lower string) bool {
	s := stripWarning(lower)
	return (strings.HasPrefix(s, "individual quota reached") && strings.Contains(s, "resets in")) ||
		agyPrepaidLine(s) || agyFiveHourLine(s) || agyThirdPartyLine(s)
}

func agyThirdPartyLine(s string) bool {
	tail, ok := strings.CutPrefix(s, "third-party quota reached")
	tail = strings.TrimRightFunc(tail, unicode.IsSpace)
	return ok && (tail == "" || strings.HasPrefix(tail, ".") || strings.HasPrefix(tail, " for ") || strings.Contains(tail, "resets in"))
}

func agyFiveHourLine(s string) bool {
	if rest, ok := afterResourceExhausted(s); ok {
		s = stripWarning(rest)
	}
	tail, ok := strings.CutPrefix(s, "5-hour usage limit reached")
	if !ok {
		return false
	}
	tail = strings.TrimRightFunc(tail, unicode.IsSpace)
	if tail == "" {
		return true
	}
	for _, p := range []string{".", " ·", " -", " select another model"} {
		if strings.HasPrefix(tail, p) {
			return true
		}
	}
	return false
}

func agyPrepaidLine(s string) bool {
	tail, ok := strings.CutPrefix(s, "your organization's prepaid balance is insufficient")
	prepaid := ok && (tail == "" || strings.HasPrefix(tail, "."))
	return prepaid || strings.TrimRightFunc(s, unicode.IsSpace) == "you have exhausted your quota on this model."
}

func afterResourceExhausted(s string) (string, bool) {
	lower := asciiLower(s)
	at := strings.Index(lower, "resource_exhausted (code ")
	if at < 0 {
		for _, marker := range []string{"resourceexhausted, http ", "resourceexhausted (http "} {
			if i := strings.Index(lower, marker); i >= 0 && (at < 0 || i < at) {
				at = i
			}
		}
	}
	if at < 0 {
		return "", false
	}
	rest := s[at:]
	colon := strings.Index(rest, "): ")
	if colon < 0 {
		return "", false
	}
	return rest[colon+len("): "):], true
}

func bucketName(lower string) (string, bool) {
	b := limitBucketOf(lower)
	switch b.kind {
	case bucketSession:
		return "five_hour", true
	case bucketWeekly:
		return "seven_day", true
	case bucketFable:
		return "fable", true
	case bucketModel:
		return b.model, true
	case bucketUnknown:
	}
	return "", false
}

func BannerBucket(text string) (string, bool) {
	return bucketName(asciiLower(text))
}

func fallbackUntil(lower, at string) (string, bool) {
	hours := int64(5)
	if k := limitBucketOf(lower).kind; k == bucketWeekly || k == bucketFable || k == bucketModel {
		hours = 24 * 7
	}
	base, ok := rstime.ParseRFC3339(at)
	if !ok {
		return "", false
	}
	return base.Add(time.Duration(hours) * time.Hour).ISOMillis(), true
}

func AgyHitMessage(line string) string {
	lower := asciiLower(line)
	best := -1
	for _, marker := range []string{"individual quota reached", "5-hour usage limit reached", "your organization's prepaid balance is insufficient", "you have exhausted your quota on this model"} {
		if i := strings.Index(lower, marker); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	if best <= 0 {
		return line
	}
	return strings.TrimSpace(line[best:])
}

func AgyResetUntil(line, at string) (string, bool) {
	_, tail, ok := strings.Cut(asciiLower(line), "resets in")
	if !ok {
		return "", false
	}
	seconds, ok := resetSeconds(tail)
	if !ok {
		return "", false
	}
	base, ok := rstime.ParseRFC3339(at)
	if !ok {
		return "", false
	}
	return base.Add(time.Duration(seconds) * time.Second).ISOMillis(), true
}

func resetSeconds(tail string) (int64, bool) {
	rs := []rune(strings.TrimLeftFunc(tail, unicode.IsSpace))
	var total int64
	i := 0
	for {
		start := i
		for i < len(rs) && isASCIIDigit(rs[i]) {
			i++
		}
		value, err := strconv.ParseInt(string(rs[start:i]), 10, 64)
		if err != nil {
			return 0, false
		}
		unitStart := i
		for i < len(rs) && isASCIIAlpha(rs[i]) {
			i++
		}
		var each int64
		switch asciiLower(string(rs[unitStart:i])) {
		case "d", "day", "days":
			each = 86_400
		case "h", "hr", "hrs", "hour", "hours":
			each = 3_600
		case "m", "min", "mins", "minute", "minutes":
			each = 60
		case "s", "sec", "secs", "second", "seconds":
			each = 1
		default:
			return 0, false
		}
		if value > (1<<63-1)/each {
			return 0, false
		}
		add := value * each
		if add > (1<<63-1)-total {
			return 0, false
		}
		total += add
		for i < len(rs) && unicode.IsSpace(rs[i]) {
			i++
		}
		if i >= len(rs) || !isASCIIDigit(rs[i]) {
			break
		}
	}
	return total, total > 0
}

func KindOf(line string) string {
	if line == modelAtCapacity {
		return "model_at_capacity"
	}
	if IsQuotaLimit(line) {
		return "quota_limit"
	}
	return "api_error"
}
