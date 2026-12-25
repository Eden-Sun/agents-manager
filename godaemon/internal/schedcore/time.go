package schedcore

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

const (
	MaxRangeSecs      = 12 * 3600
	MaxSlots          = 8
	MaxSlotLabelChars = 20
	MinIntervalSecs   = 60
	MaxIntervalSecs   = 366 * 24 * 3600

	minUnixSecs = -8334601228800
	maxUnixSecs = 8210266876799
)

type Slot struct {
	Time  string  `json:"time"`
	Label string  `json:"label"`
	Until *string `json:"until,omitempty"`
}

type Spec struct {
	Mode      string     `json:"mode"`
	At        string     `json:"at,omitempty"`
	EverySecs int64      `json:"every_secs,omitempty"`
	Anchor    *time.Time `json:"anchor,omitempty"`
	Time      string     `json:"time,omitempty"`
	Slots     []Slot     `json:"slots,omitempty"`
	Weekdays  []uint8    `json:"weekdays,omitempty"`
	Holidays  string     `json:"holidays,omitempty"`
}

type RangeError struct {
	Code    string
	Message string
}

func (e *RangeError) Error() string {
	return e.Message
}

type Hit struct {
	When  time.Time
	Label string
}

type SlotHit struct {
	Slot  Slot
	Label string
	End   time.Time
}

type RanOccurrence struct {
	When  time.Time
	Label string
}

type Picker func(lo, hi int64) int64

func randomPick(lo, hi int64) int64 {
	return lo + rand.Int64N(hi-lo+1)
}

var (
	reTOD   = regexp.MustCompile(`^\s*(\d{1,2})\s*:\s*(\d{1,2})(?:\s*:\s*(\d{1,2})(?:\.(\d+))?)?\s*$`)
	reLocal = regexp.MustCompile(`^\s*(\d{4})\s*-\s*(\d{1,2})\s*-\s*(\d{1,2})\s*T\s*(\d{1,2})\s*:\s*(\d{1,2})\s*:\s*(\d{1,2})(?:\.(\d+))?\s*$`)
)

func fracNanos(frac string) int {
	if len(frac) > 9 {
		frac = frac[:9]
	}
	for len(frac) < 9 {
		frac += "0"
	}
	n, _ := strconv.Atoi(frac)
	return n
}

func parseTOD(s string) (time.Duration, error) {
	m := reTOD.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("時間格式不對：%s", s)
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec := 0
	if m[3] != "" {
		sec, _ = strconv.Atoi(m[3])
	}
	if h > 23 || mi > 59 || sec > 59 {
		return 0, fmt.Errorf("時間格式不對：%s", s)
	}
	return time.Duration(h*3600+mi*60+sec)*time.Second + time.Duration(fracNanos(m[4])), nil
}

func parseLocal(s string) (time.Time, error) {
	full := s
	if len(s) == 16 {
		full = s + ":00"
	}
	m := reLocal.FindStringSubmatch(full)
	if m == nil {
		return time.Time{}, fmt.Errorf("日期時間格式不對：%s", s)
	}
	n := make([]int, 6)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	t := time.Date(n[0], time.Month(n[1]), n[2], n[3], n[4], n[5], fracNanos(m[7]), time.UTC)
	if t.Year() != n[0] || int(t.Month()) != n[1] || t.Day() != n[2] || t.Hour() != n[3] || t.Minute() != n[4] || t.Second() != n[5] {
		return time.Time{}, fmt.Errorf("日期時間格式不對：%s", s)
	}
	return t, nil
}

func parseTZ(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("不認得的時區：%s", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("不認得的時區：%s", name)
	}
	return loc, nil
}

func resolve(loc *time.Location, wall time.Time) (time.Time, bool) {
	var found []time.Time
	for _, probe := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
		_, off := wall.Add(probe).In(loc).Zone()
		cand := wall.Add(-time.Duration(off) * time.Second)
		if _, got := cand.In(loc).Zone(); got != off {
			continue
		}
		dup := false
		for _, f := range found {
			dup = dup || f.Equal(cand)
		}
		if !dup {
			found = append(found, cand)
		}
	}
	if len(found) == 0 {
		return time.Time{}, false
	}
	earliest := found[0]
	for _, c := range found[1:] {
		if c.Before(earliest) {
			earliest = c
		}
	}
	return earliest, true
}

func localDate(when time.Time, loc *time.Location) time.Time {
	y, m, d := when.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func wallAt(date time.Time, tod time.Duration) time.Time {
	return date.Add(tod)
}

func mondayIndex(t time.Time) int {
	return (int(t.Weekday()) + 6) % 7
}

func checkInterval(everySecs int64) error {
	if everySecs < MinIntervalSecs || everySecs > MaxIntervalSecs {
		return fmt.Errorf("固定間隔要在 %d 秒到 %d 秒之間", MinIntervalSecs, MaxIntervalSecs)
	}
	return nil
}

func slotList(tod string, slots []Slot) []Slot {
	if len(slots) == 0 {
		return []Slot{{Time: tod}}
	}
	return slots
}

func checkSlots(slots []Slot) error {
	if len(slots) > MaxSlots {
		return fmt.Errorf("時段最多 %d 個", MaxSlots)
	}
	seen := map[time.Duration]bool{}
	for _, slot := range slots {
		t, err := parseTOD(slot.Time)
		if err != nil {
			return err
		}
		if slot.Until != nil {
			end, err := parseTOD(*slot.Until)
			if err != nil {
				return &RangeError{Code: "slot_until_invalid", Message: fmt.Sprintf("隨機區間的結束時間格式不對：%s", *slot.Until)}
			}
			if end <= t {
				return &RangeError{Code: "slot_range_not_after_start", Message: fmt.Sprintf("隨機區間的結束時間 %s 必須晚於開始時間 %s（不可跨午夜）", *slot.Until, slot.Time)}
			}
			if end-t > MaxRangeSecs*time.Second {
				return &RangeError{Code: "slot_range_too_long", Message: fmt.Sprintf("隨機區間最長 12 小時：%s–%s", slot.Time, *slot.Until)}
			}
		}
		if utf8.RuneCountInString(slot.Label) > MaxSlotLabelChars {
			return fmt.Errorf("時段標籤不能超過 %d 字", MaxSlotLabelChars)
		}
		if seen[t] {
			return fmt.Errorf("時段時間重複：%s", slot.Time)
		}
		seen[t] = true
	}
	return nil
}

func weekdaysOf(weekdays []uint8) *[7]bool {
	var set [7]bool
	for _, d := range weekdays {
		if d < 7 {
			set[d] = true
		}
	}
	return &set
}

func validWeekdays(weekdays []uint8) bool {
	if len(weekdays) == 0 {
		return false
	}
	for _, d := range weekdays {
		if d > 6 {
			return false
		}
	}
	return true
}

func checkHolidays(mode, holidays string) error {
	switch holidays {
	case "":
		return nil
	case "skip":
		if mode == "daily" || mode == "weekly" {
			return nil
		}
		return fmt.Errorf("國定假日設定只能用在每天或每週排程")
	case "only":
		if mode == "daily" {
			return nil
		}
		return fmt.Errorf("只在國定假日執行只能用在每天排程")
	}
	return fmt.Errorf("國定假日設定只能是 skip 或 only，收到 %s", holidays)
}

func dayOK(holidays string, days *[7]bool, date time.Time) bool {
	if days != nil && !days[mondayIndex(date)] {
		return false
	}
	switch holidays {
	case "skip":
		return !IsHolidayDate(date.Format("2006-01-02"))
	case "only":
		return IsHolidayDate(date.Format("2006-01-02"))
	}
	return true
}

func ValidateAndFirst(spec Spec, tzName string, now time.Time) (time.Time, bool, error) {
	loc, err := parseTZ(tzName)
	if err != nil {
		return time.Time{}, false, err
	}
	if err := checkHolidays(spec.Mode, spec.Holidays); err != nil {
		return time.Time{}, false, err
	}
	switch spec.Mode {
	case "once":
		local, err := parseLocal(spec.At)
		if err != nil {
			return time.Time{}, false, err
		}
		when, ok := resolve(loc, local)
		if !ok {
			return time.Time{}, false, fmt.Errorf("%s 在 %s 時區不存在（夏令時間跳過），請重新選時間", spec.At, tzName)
		}
		if !when.After(now) {
			return time.Time{}, false, fmt.Errorf("單次時間 %s 已經過去，請選未來的時間", spec.At)
		}
		return when, true, nil
	case "interval":
		if err := checkInterval(spec.EverySecs); err != nil {
			return time.Time{}, false, err
		}
	case "daily":
		if err := checkSlots(slotList(spec.Time, spec.Slots)); err != nil {
			return time.Time{}, false, err
		}
	case "weekly":
		if err := checkSlots(slotList(spec.Time, spec.Slots)); err != nil {
			return time.Time{}, false, err
		}
		if !validWeekdays(spec.Weekdays) {
			return time.Time{}, false, fmt.Errorf("每週至少選一天，星期只能是 0（週一）到 6（週日）")
		}
	default:
		return time.Time{}, false, fmt.Errorf("不認得的排程模式：%s", spec.Mode)
	}
	return NextAfter(spec, tzName, now)
}

func NextAfter(spec Spec, tzName string, after time.Time) (time.Time, bool, error) {
	hit, ok, err := NextSlotAfter(spec, tzName, after)
	return hit.When, ok, err
}

func NextSlotAfter(spec Spec, tzName string, after time.Time) (Hit, bool, error) {
	return NextSlotAfterWith(spec, tzName, after, randomPick)
}

func NextSlotAfterWith(spec Spec, tzName string, after time.Time, pick Picker) (Hit, bool, error) {
	loc, err := parseTZ(tzName)
	if err != nil {
		return Hit{}, false, err
	}
	switch spec.Mode {
	case "daily":
		return earliestSlot(loc, slotList(spec.Time, spec.Slots), nil, spec.Holidays, after, pick)
	case "weekly":
		return earliestSlot(loc, slotList(spec.Time, spec.Slots), weekdaysOf(spec.Weekdays), spec.Holidays, after, pick)
	default:
		when, ok, err := nextPlain(spec, loc, after)
		return Hit{When: when}, ok, err
	}
}

func sameSlot(a, b Slot) bool {
	if a.Time != b.Time || a.Label != b.Label {
		return false
	}
	if a.Until == nil || b.Until == nil {
		return a.Until == nil && b.Until == nil
	}
	return *a.Until == *b.Until
}

func slotIndex(slots []Slot, slot Slot) int {
	for i, s := range slots {
		if sameSlot(s, slot) {
			return i
		}
	}
	return -1
}

func mapOldSlot(oldSlots, newSlots []Slot, newSpec Spec, tzName string, oldIdx int, when time.Time) int {
	target := -1
	if oldIdx >= 0 && oldIdx < len(oldSlots) {
		for i, s := range newSlots {
			if s.Time == oldSlots[oldIdx].Time {
				target = i
				break
			}
		}
		if target < 0 && len(oldSlots) == len(newSlots) {
			newTimes := map[string]bool{}
			for _, s := range newSlots {
				newTimes[s.Time] = true
			}
			oldTimes := map[string]bool{}
			for _, s := range oldSlots {
				oldTimes[s.Time] = true
			}
			var oldUnmatched, newUnmatched []int
			for i, s := range oldSlots {
				if !newTimes[s.Time] {
					oldUnmatched = append(oldUnmatched, i)
				}
			}
			for i, s := range newSlots {
				if !oldTimes[s.Time] {
					newUnmatched = append(newUnmatched, i)
				}
			}
			for pos, oi := range oldUnmatched {
				if oi == oldIdx && pos < len(newUnmatched) {
					target = newUnmatched[pos]
				}
			}
		}
	}
	if target < 0 {
		if hit, found, herr := SlotAt(newSpec, tzName, when); herr == nil && found {
			target = slotIndex(newSlots, hit.Slot)
		}
	}
	return target
}

func NextAfterEdit(oldSpec, newSpec Spec, oldTZ, tzName string, now time.Time, oldNextDue *time.Time, wasEnabled bool, ran []RanOccurrence, pick Picker) (time.Time, bool, error) {
	if pick == nil {
		pick = randomPick
	}
	loc, err := parseTZ(tzName)
	if err != nil {
		return time.Time{}, false, err
	}
	oldSlots := slotList(oldSpec.Time, oldSpec.Slots)
	newSlots := slotList(newSpec.Time, newSpec.Slots)
	today := localDate(now, loc)
	ranNew := map[int]bool{}
	for _, r := range ran {
		if !localDate(r.When, loc).Equal(today) {
			continue
		}
		target := -1
		oldIdx := -1
		if hit, found, herr := SlotAt(oldSpec, oldTZ, r.When); herr == nil && found {
			oldIdx = slotIndex(oldSlots, hit.Slot)
		}
		if oldIdx < 0 && r.Label != "" {
			for i, s := range oldSlots {
				if s.Label == r.Label {
					oldIdx = i
					break
				}
			}
		}
		target = mapOldSlot(oldSlots, newSlots, newSpec, tzName, oldIdx, r.When)
		if target >= 0 {
			ranNew[target] = true
		}
	}
	if oldNextDue != nil {
		for idx, slot := range oldSlots {
			sub := Spec{Mode: oldSpec.Mode, Weekdays: oldSpec.Weekdays, Holidays: oldSpec.Holidays, Time: slot.Time, Slots: []Slot{slot}}
			hit, ok, herr := NextSlotAfterWith(sub, oldTZ, now, func(lo, hi int64) int64 { return lo })
			if herr != nil {
				return time.Time{}, false, herr
			}
			if !ok || !localDate(hit.When, loc).Equal(today) {
				continue
			}
			sh, found, serr := SlotAt(oldSpec, oldTZ, hit.When)
			if serr != nil {
				return time.Time{}, false, serr
			}
			if !found || !sh.End.Before(*oldNextDue) {
				continue
			}
			if target := mapOldSlot(oldSlots, newSlots, newSpec, tzName, idx, hit.When); target >= 0 {
				ranNew[target] = true
			}
		}
	}
	var best time.Time
	have := false
	cursor := now
	for iter := 0; iter < 64; iter++ {
		hit, ok, herr := NextSlotAfterWith(newSpec, tzName, cursor, pick)
		if herr != nil {
			return time.Time{}, false, herr
		}
		if !ok {
			break
		}
		slotIdx := -1
		var slotEnd time.Time
		if sh, found, serr := SlotAt(newSpec, tzName, hit.When); serr == nil && found {
			slotIdx = slotIndex(newSlots, sh.Slot)
			slotEnd = sh.End
		}
		if slotIdx >= 0 && ranNew[slotIdx] && localDate(hit.When, loc).Equal(today) {
			cursor = hit.When
			if slotEnd.After(cursor) {
				cursor = slotEnd
			}
			continue
		}
		best = hit.When
		have = true
		break
	}
	if wasEnabled && oldNextDue != nil {
		if hit, found, herr := SlotAt(newSpec, tzName, *oldNextDue); herr == nil && found {
			idx := slotIndex(newSlots, hit.Slot)
			if !(idx >= 0 && ranNew[idx] && localDate(*oldNextDue, loc).Equal(today)) {
				if !have || oldNextDue.Before(best) {
					best = *oldNextDue
					have = true
				}
			}
		}
	}
	return best, have, nil
}

func SlotLabelAt(spec Spec, tzName string, when time.Time) (string, bool, error) {
	hit, ok, err := SlotAt(spec, tzName, when)
	return hit.Label, ok, err
}

func SlotAt(spec Spec, tzName string, when time.Time) (SlotHit, bool, error) {
	loc, err := parseTZ(tzName)
	if err != nil {
		return SlotHit{}, false, err
	}
	var days *[7]bool
	var slots []Slot
	switch spec.Mode {
	case "daily":
		slots = slotList(spec.Time, spec.Slots)
	case "weekly":
		days = weekdaysOf(spec.Weekdays)
		slots = slotList(spec.Time, spec.Slots)
	default:
		return SlotHit{}, false, nil
	}
	day := localDate(when, loc)
	for _, slot := range slots {
		start, err := parseTOD(slot.Time)
		if err != nil {
			return SlotHit{}, false, err
		}
		if slot.Until != nil {
			end, err := parseTOD(*slot.Until)
			if err != nil {
				return SlotHit{}, false, err
			}
			if !dayOK(spec.Holidays, days, day) {
				continue
			}
			lo, ok1 := resolve(loc, wallAt(day, start))
			hi, ok2 := resolve(loc, wallAt(day, end))
			if !ok1 || !ok2 {
				continue
			}
			if !when.Before(lo) && !when.After(hi) {
				return SlotHit{Slot: slot, Label: slot.Label, End: hi}, true, nil
			}
			continue
		}
		got, ok := dailyLike(loc, start, days, spec.Holidays, when.Add(-time.Millisecond))
		if ok && got.Equal(when) {
			return SlotHit{Slot: slot, Label: slot.Label, End: when}, true, nil
		}
	}
	return SlotHit{}, false, nil
}

type candidate struct {
	lo, hi time.Time
	label  string
}

func earliestSlot(loc *time.Location, slots []Slot, days *[7]bool, holidays string, after time.Time, pick Picker) (Hit, bool, error) {
	var best *candidate
	for _, slot := range slots {
		start, err := parseTOD(slot.Time)
		if err != nil {
			return Hit{}, false, err
		}
		var c *candidate
		if slot.Until == nil {
			if w, ok := dailyLike(loc, start, days, holidays, after); ok {
				c = &candidate{lo: w, hi: w, label: slot.Label}
			}
		} else {
			end, err := parseTOD(*slot.Until)
			if err != nil {
				return Hit{}, false, err
			}
			if lo, hi, ok := windowLike(loc, start, end, days, holidays, after); ok {
				c = &candidate{lo: lo, hi: hi, label: slot.Label}
			}
		}
		if c != nil && (best == nil || c.lo.Before(best.lo)) {
			best = c
		}
	}
	if best == nil {
		return Hit{}, false, nil
	}
	when := best.lo
	if !best.lo.Equal(best.hi) {
		lo, hi := best.lo.Unix(), best.hi.Unix()
		v := min(max(pick(lo, hi), lo), hi)
		when = time.Unix(v, 0).UTC()
	}
	return Hit{When: when, Label: best.label}, true, nil
}

func windowLike(loc *time.Location, start, end time.Duration, days *[7]bool, holidays string, after time.Time) (time.Time, time.Time, bool) {
	first := localDate(after, loc)
	floor := time.Unix(after.Unix()+1, 0).UTC()
	for off := 0; off < 400; off++ {
		date := first.AddDate(0, 0, off)
		if !dayOK(holidays, days, date) {
			continue
		}
		lo, ok1 := resolve(loc, wallAt(date, start))
		hi, ok2 := resolve(loc, wallAt(date, end))
		if !ok1 || !ok2 {
			continue
		}
		if lo.Before(floor) {
			lo = floor
		}
		if !lo.After(hi) {
			return lo, hi, true
		}
	}
	return time.Time{}, time.Time{}, false
}

func nextPlain(spec Spec, loc *time.Location, after time.Time) (time.Time, bool, error) {
	switch spec.Mode {
	case "once":
		local, err := parseLocal(spec.At)
		if err != nil {
			return time.Time{}, false, err
		}
		when, ok := resolve(loc, local)
		if !ok || !when.After(after) {
			return time.Time{}, false, nil
		}
		return when, true, nil
	case "interval":
		if err := checkInterval(spec.EverySecs); err != nil {
			return time.Time{}, false, err
		}
		if spec.Anchor == nil {
			return time.Time{}, false, fmt.Errorf("固定間隔缺少 anchor")
		}
		anchor := spec.Anchor.UTC()
		if after.Before(anchor) {
			return anchor, true, nil
		}
		diff := after.Unix() - anchor.Unix()
		if after.Nanosecond() < anchor.Nanosecond() {
			diff--
		}
		k := diff/spec.EverySecs + 1
		if k > maxUnixSecs/spec.EverySecs {
			return time.Time{}, false, fmt.Errorf("固定間隔的下一次時間超出可表示的範圍")
		}
		offset := k * spec.EverySecs
		if offset > maxUnixSecs-anchor.Unix() {
			return time.Time{}, false, fmt.Errorf("固定間隔的下一次時間超出可表示的範圍")
		}
		return time.Unix(anchor.Unix()+offset, int64(anchor.Nanosecond())).UTC(), true, nil
	default:
		return time.Time{}, false, fmt.Errorf("不認得的排程模式：%s", spec.Mode)
	}
}

func dailyLike(loc *time.Location, tod time.Duration, days *[7]bool, holidays string, after time.Time) (time.Time, bool) {
	start := localDate(after, loc)
	for off := 0; off < 400; off++ {
		date := start.AddDate(0, 0, off)
		if !dayOK(holidays, days, date) {
			continue
		}
		when, ok := resolve(loc, wallAt(date, tod))
		if ok && when.After(after) {
			return when, true
		}
	}
	return time.Time{}, false
}
