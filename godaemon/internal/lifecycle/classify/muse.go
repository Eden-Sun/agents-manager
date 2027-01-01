package classify

import (
	"regexp"
	"strings"
)

var museQuotaRefusal = regexp.MustCompile(`^(?:API error 429(?: \[request_id=[A-Za-z0-9-]+\])?: )?Subscription quota exhausted\.(?: Your usage window resets at (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))\.)?(?: \(rate_limit_error\))?$`)

func MuseQuotaRefusal(text string) (resets string, ok bool) {
	m := museQuotaRefusal.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return "", false
	}
	return m[1], true
}
