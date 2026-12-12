package consolebalance

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type parseOutcome int

const (
	parseFailed parseOutcome = iota
	parseLoggedOut
	parseOK
)

type grant struct {
	Remaining float64 `json:"remaining_usd"`
	Total     float64 `json:"total_usd"`
	ExpiresOn *string `json:"expires_on"`
}

type billing struct {
	purchased   float64
	promotional float64
	promotions  []grant
}

var (
	balanceLabels = []string{"credit balance", "額度餘額", "信用餘額", "點數餘額", "额度余额", "信用余额", "点数余额"}
	promoLabels   = []string{"promotional", "promo credit", "促銷", "促销", "優惠", "优惠", "推廣", "推广"}
	loginLabels   = []string{
		"continuewithgoogle", "continuewithemail", "使用google繼續", "使用google继续", "使用google帳戶繼續", "使用google账号继续",
		"使用google帳號繼續", "使用電子郵件繼續", "使用电子邮件继续",
	}
	months = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
)

func containsAny(s string, needles []string) bool {
	return slices.ContainsFunc(needles, func(n string) bool { return strings.Contains(s, n) })
}

func digit(c rune) bool { return c >= '0' && c <= '9' }

func amountRune(c rune) bool { return digit(c) || c == ',' || c == '.' }

func parseAmount(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || !digit(rune(s[0])) || strings.ContainsFunc(s, func(c rune) bool { return !amountRune(c) }) {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	return v, err == nil && !math.IsInf(v, 0)
}

func parseMoney(s string) (float64, bool) {
	amount, ok := strings.CutPrefix(strings.TrimPrefix(strings.TrimSpace(s), "US"), "$")
	if !ok {
		return 0, false
	}
	return parseAmount(amount)
}

func splitMoney(line string) (amounts []float64, rest string) {
	var out strings.Builder
	for line != "" {
		at := strings.IndexByte(line, '$')
		if at < 0 {
			out.WriteString(line)
			break
		}
		out.WriteString(line[:at])
		line = line[at+1:]
		end := strings.IndexFunc(line, func(c rune) bool { return !amountRune(c) })
		if end < 0 {
			end = len(line)
		}
		if v, ok := parseAmount(strings.TrimRight(line[:end], ",.")); ok {
			amounts = append(amounts, v)
		}
		line = line[end:]
	}
	return amounts, compact(out.String())
}

func compact(s string) string {
	return strings.ToLower(strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			return -1
		}
		return c
	}, s))
}

func isBalanceLabel(line string) bool {
	l := strings.ToLower(line)
	return containsAny(l, balanceLabels) || l == "餘額" || l == "余额"
}

func isPromoLine(line string) bool { return containsAny(strings.ToLower(line), promoLabels) }

func dateOf(y, m, d int64) (time.Time, bool) {
	if m < 1 || m > 12 || d < 1 || d > 31 || y < -262143 || y > 262142 {
		return time.Time{}, false
	}
	t := time.Date(int(y), time.Month(m), int(d), 0, 0, 0, 0, time.UTC)
	return t, t.Month() == time.Month(m)
}

func numericDate(token string) (time.Time, bool) {
	if strings.Contains(token, "年") {
		token = strings.NewReplacer("年", "-", "月", "-", "日", "").Replace(token)
	}
	parts := strings.Split(strings.NewReplacer("/", "-", ".", "-").Replace(token), "-")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	var n [3]int64
	for i, p := range parts {
		if p == "" || strings.ContainsFunc(p, func(c rune) bool { return !digit(c) }) {
			return time.Time{}, false
		}
		if v, err := strconv.ParseUint(p, 10, 32); err == nil {
			n[i] = int64(v)
		}
	}
	switch {
	case len(parts[0]) == 4:
		return dateOf(n[0], n[1], n[2])
	case len(parts[2]) == 4 && n[0] > 12:
		return dateOf(n[2], n[1], n[0])
	case len(parts[2]) == 4:
		return dateOf(n[2], n[0], n[1])
	}
	return time.Time{}, false
}

func findDates(line string) []time.Time {
	var out []time.Time
	for _, token := range strings.FieldsFunc(line, func(c rune) bool { return !digit(c) && !strings.ContainsRune("/-.年月日", c) }) {
		if d, ok := numericDate(token); ok {
			out = append(out, d)
		}
	}
	words := strings.FieldsFunc(line, func(c rune) bool { return unicode.IsSpace(c) || c == ',' })
	for i := 0; i+2 < len(words); i++ {
		name := strings.ToLower(strings.TrimRight(words[i], "."))
		month := slices.IndexFunc(months, func(m string) bool { return strings.HasPrefix(name, m) })
		if month < 0 {
			continue
		}
		day, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimRightFunc(words[i+1], func(c rune) bool { return !digit(c) }), "+"), 10, 32)
		if err != nil {
			continue
		}
		year, err := strconv.ParseInt(words[i+2], 10, 32)
		if err != nil {
			continue
		}
		if d, ok := dateOf(year, int64(month)+1, int64(day)); ok {
			out = append(out, d)
		}
	}
	return out
}

func dayText(t time.Time) string { return fmt.Sprintf("%04d-%02d-%02d", t.Year(), t.Month(), t.Day()) }

func moneyPair(line string) (low, high float64, ok, clean bool) {
	amounts, rest := splitMoney(line)
	if len(amounts) != 2 || utf8.RuneCountInString(rest) > 6 {
		return 0, 0, false, false
	}
	return min(amounts[0], amounts[1]), max(amounts[0], amounts[1]), true, !strings.ContainsFunc(rest, digit)
}

func purchasedOf(lines []string) (float64, bool) {
	for i, line := range lines {
		if !isBalanceLabel(line) {
			continue
		}
		if same, _ := splitMoney(line); len(same) == 1 && !isPromoLine(line) {
			return same[0], true
		}
		for _, next := range lines[i+1 : min(i+9, len(lines))] {
			if v, ok := parseMoney(next); ok {
				return v, true
			}
		}
	}
	return 0, false
}

func promotionsOf(lines []string) []grant {
	out := []grant{}
	for i := 0; i < len(lines); {
		remaining, total, ok, clean := moneyPair(lines[i])
		if !ok || !clean {
			i++
			continue
		}
		var dates []time.Time
		next := i + 1
		for next < len(lines) && next <= i+6 {
			if _, _, another, _ := moneyPair(lines[next]); another {
				break
			}
			if dates = append(dates, findDates(lines[next])...); len(dates) >= 2 {
				break
			}
			next++
		}
		entry := grant{Remaining: remaining, Total: total}
		if len(dates) > 0 {
			day := dayText(slices.MaxFunc(dates, time.Time.Compare))
			entry.ExpiresOn = &day
		}
		out = append(out, entry)
		i = next
	}
	return out
}

func parseBilling(text string) (billing, parseOutcome) {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	purchased, ok := purchasedOf(lines)
	if !ok {
		if containsAny(compact(text), loginLabels) {
			return billing{}, parseLoggedOut
		}
		return billing{}, parseFailed
	}
	page := billing{purchased: purchased, promotions: promotionsOf(lines)}
	for _, line := range lines {
		if amounts, _ := splitMoney(line); len(amounts) == 1 && isPromoLine(line) {
			page.promotional = amounts[0]
			return page, parseOK
		}
	}
	for _, p := range page.promotions {
		page.promotional += p.Remaining
	}
	return page, parseOK
}
