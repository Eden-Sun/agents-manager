package schedcore

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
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
	When      time.Time
	Label     string
	CreatedAt time.Time
}

type DayDone struct {
	Date  string   `json:"date"`
	Slots []string `json:"slots"`
	At    string   `json:"at,omitempty"`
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

func LocalDateString(tzName string, when time.Time) (string, error) {
	loc, err := parseTZ(tzName)
	if err != nil {
		return "", err
	}
	return localDate(when, loc).Format("2006-01-02"), nil
}

func sameTOD(a, b string) bool {
	da, ea := parseTOD(a)
	db, eb := parseTOD(b)
	if ea != nil || eb != nil {
		return a == b
	}
	return da == db
}

func slotTOD(s Slot) time.Duration {
	d, err := parseTOD(s.Time)
	if err != nil {
		return 0
	}
	return d
}

func mapDoneSlots(oldSlots, newSlots []Slot, doneOld map[int]bool) map[int]bool {
	pairedOld := map[int]int{}
	pairedNew := map[int]bool{}
	pair := func(i, j int) {
		pairedOld[i] = j
		pairedNew[j] = true
	}
	oldLabelCount := map[string]int{}
	for _, s := range oldSlots {
		if s.Label != "" {
			oldLabelCount[s.Label]++
		}
	}
	newLabelCount := map[string]int{}
	for _, s := range newSlots {
		if s.Label != "" {
			newLabelCount[s.Label]++
		}
	}
	for i, s := range oldSlots {
		if s.Label == "" || oldLabelCount[s.Label] != 1 || newLabelCount[s.Label] != 1 {
			continue
		}
		for j, ns := range newSlots {
			if ns.Label == s.Label && !pairedNew[j] {
				pair(i, j)
				break
			}
		}
	}
	for i, s := range oldSlots {
		if _, done := pairedOld[i]; done {
			continue
		}
		for j, ns := range newSlots {
			if !pairedNew[j] && sameTOD(s.Time, ns.Time) {
				pair(i, j)
				break
			}
		}
	}
	doneNew := map[int]bool{}
	for i, j := range pairedOld {
		if doneOld[i] {
			doneNew[j] = true
		}
	}
	var restOld []int
	for i := range oldSlots {
		if _, done := pairedOld[i]; doneOld[i] && !done {
			restOld = append(restOld, i)
		}
	}
	slices.SortFunc(restOld, func(a, b int) int {
		da, db := slotTOD(oldSlots[a]), slotTOD(oldSlots[b])
		if da != db {
			if da < db {
				return -1
			}
			return 1
		}
		return a - b
	})
	var pool []int
	for j := range newSlots {
		if !pairedNew[j] {
			pool = append(pool, j)
		}
	}
	slices.SortFunc(pool, func(a, b int) int {
		da, db := slotTOD(newSlots[a]), slotTOD(newSlots[b])
		if da != db {
			if da < db {
				return -1
			}
			return 1
		}
		return a - b
	})
	for _, i := range restOld {
		if len(pool) == 0 {
			break
		}
		tod := slotTOD(oldSlots[i])
		bestPos := 0
		bestDiff := slotTOD(newSlots[pool[0]]) - tod
		if bestDiff < 0 {
			bestDiff = -bestDiff
		}
		for pos := 1; pos < len(pool); pos++ {
			d := slotTOD(newSlots[pool[pos]]) - tod
			if d < 0 {
				d = -d
			}
			if d < bestDiff {
				bestDiff = d
				bestPos = pos
			}
		}
		doneNew[pool[bestPos]] = true
		pool = append(pool[:bestPos], pool[bestPos+1:]...)
	}
	return doneNew
}

func NextExcludingDone(spec Spec, tzName string, after time.Time, done *DayDone, pick Picker) (Hit, bool, error) {
	if pick == nil {
		pick = randomPick
	}
	cursor := after
	for iter := 0; iter < 64; iter++ {
		hit, ok, err := NextSlotAfterWith(spec, tzName, cursor, pick)
		if err != nil {
			return Hit{}, false, err
		}
		if !ok {
			return Hit{}, false, nil
		}
		if done != nil && len(done.Slots) > 0 {
			if sh, found, serr := SlotAt(spec, tzName, hit.When); serr == nil && found {
				if ds, derr := LocalDateString(tzName, hit.When); derr == nil && ds == done.Date {
					doneHit := false
					for _, st := range done.Slots {
						if sameTOD(sh.Slot.Time, st) {
							doneHit = true
							break
						}
					}
					if doneHit {
						cursor = hit.When
						if sh.End.After(cursor) {
							cursor = sh.End
						}
						continue
					}
				}
			}
		}
		return hit, true, nil
	}
	return Hit{}, false, nil
}

func CheckTZ(tzName string) error {
	_, err := parseTZ(tzName)
	return err
}

func sameStartEnd(a, b Slot) bool {
	if !sameTOD(a.Time, b.Time) {
		return false
	}
	if a.Until == nil || b.Until == nil {
		return a.Until == nil && b.Until == nil
	}
	return sameTOD(*a.Until, *b.Until)
}

func computeDone(oldSpec, newSpec Spec, oldTZ string, loc, oldLoc *time.Location, now, today time.Time, oldNextDue *time.Time, wasEnabled bool, stored *DayDone, ran []RanOccurrence) (map[int]bool, map[int]bool, *DayDone, error) {
	oldSlots := slotList(oldSpec.Time, oldSpec.Slots)
	newSlots := slotList(newSpec.Time, newSpec.Slots)
	doneOld := map[int]bool{}
	if oldSpec.Mode == "daily" || oldSpec.Mode == "weekly" {
		storedValid := stored != nil && oldLoc != nil && stored.Date == localDate(now, oldLoc).Format("2006-01-02")
		if storedValid {
			for _, st := range stored.Slots {
				for i, s := range oldSlots {
					if sameTOD(s.Time, st) {
						doneOld[i] = true
						break
					}
				}
			}
		}
		var threshold time.Time
		if storedValid && stored.At != "" {
			threshold, _ = time.Parse(time.RFC3339, stored.At)
		}
		for _, r := range ran {
			if !localDate(r.When, loc).Equal(today) {
				continue
			}
			if !threshold.IsZero() && !r.CreatedAt.After(threshold) {
				continue
			}
			oldIdx := -1
			if hit, found, herr := SlotAt(oldSpec, oldTZ, r.When); herr == nil && found && hit.Slot.Label == r.Label {
				oldIdx = slotIndex(oldSlots, hit.Slot)
			}
			if oldIdx >= 0 {
				doneOld[oldIdx] = true
			}
		}
		if wasEnabled && oldLoc != nil && oldNextDue != nil {
			for _, slot := range oldSlots {
				sub := Spec{Mode: oldSpec.Mode, Weekdays: oldSpec.Weekdays, Holidays: oldSpec.Holidays, Time: slot.Time, Slots: []Slot{slot}}
				hit, ok, herr := NextSlotAfterWith(sub, oldTZ, now, func(lo, hi int64) int64 { return lo })
				if herr != nil {
					return nil, nil, nil, herr
				}
				if !ok || !localDate(hit.When, loc).Equal(today) {
					continue
				}
				sh, found, serr := SlotAt(oldSpec, oldTZ, hit.When)
				if serr != nil {
					return nil, nil, nil, serr
				}
				if !found || !sh.End.Before(*oldNextDue) {
					continue
				}
				if si := slotIndex(oldSlots, sh.Slot); si >= 0 {
					doneOld[si] = true
				}
			}
		}
	}
	doneNew := map[int]bool{}
	if oldSpec.Mode == "daily" || oldSpec.Mode == "weekly" {
		doneNew = mapDoneSlots(oldSlots, newSlots, doneOld)
	}
	var doneStarts []string
	for j, s := range newSlots {
		if doneNew[j] {
			doneStarts = append(doneStarts, s.Time)
		}
	}
	var doneOut *DayDone
	if len(doneStarts) > 0 {
		doneOut = &DayDone{Date: today.Format("2006-01-02"), Slots: doneStarts, At: now.Format(time.RFC3339)}
	}
	return doneOld, doneNew, doneOut, nil
}

func DoneAfterEdit(oldSpec, newSpec Spec, oldTZ, tzName string, now time.Time, oldNextDue *time.Time, wasEnabled bool, stored *DayDone, ran []RanOccurrence) (*DayDone, error) {
	loc, err := parseTZ(tzName)
	if err != nil {
		return nil, err
	}
	oldLoc, _ := parseTZ(oldTZ)
	_, _, doneOut, err := computeDone(oldSpec, newSpec, oldTZ, loc, oldLoc, now, localDate(now, loc), oldNextDue, wasEnabled, stored, ran)
	return doneOut, err
}

func specDayAllowed(spec Spec, date time.Time) bool {
	var days *[7]bool
	if spec.Mode == "weekly" {
		days = weekdaysOf(spec.Weekdays)
	}
	return dayOK(spec.Holidays, days, date)
}

func NextAfterEdit(oldSpec, newSpec Spec, oldTZ, tzName string, now time.Time, oldNextDue *time.Time, wasEnabled bool, stored *DayDone, ran []RanOccurrence, pick Picker) (time.Time, bool, *DayDone, error) {
	if pick == nil {
		pick = randomPick
	}
	loc, err := parseTZ(tzName)
	if err != nil {
		return time.Time{}, false, nil, err
	}
	oldLoc, _ := parseTZ(oldTZ)
	oldSlots := slotList(oldSpec.Time, oldSpec.Slots)
	newSlots := slotList(newSpec.Time, newSpec.Slots)
	today := localDate(now, loc)
	dailyOld := oldSpec.Mode == "daily" || oldSpec.Mode == "weekly"
	doneOld, doneNew, doneOut, err := computeDone(oldSpec, newSpec, oldTZ, loc, oldLoc, now, today, oldNextDue, wasEnabled, stored, ran)
	if err != nil {
		return time.Time{}, false, nil, err
	}
	dueKept := false
	dueOldIdx := -1
	if dailyOld && wasEnabled && oldNextDue != nil && !oldNextDue.After(now) && specDayAllowed(newSpec, localDate(*oldNextDue, loc)) {
		dueKept = true
		if oh, found, _ := SlotAt(oldSpec, oldTZ, *oldNextDue); found {
			if oi := slotIndex(oldSlots, oh.Slot); oi >= 0 {
				if doneOld[oi] {
					dueKept = false
				} else {
					dueOldIdx = oi
				}
			}
		}
	}
	if dueKept && dueOldIdx >= 0 && localDate(*oldNextDue, loc).Equal(today) {
		doneOld[dueOldIdx] = true
		doneNew = mapDoneSlots(oldSlots, newSlots, doneOld)
		var doneStarts []string
		for j, s := range newSlots {
			if doneNew[j] {
				doneStarts = append(doneStarts, s.Time)
			}
		}
		doneOut = &DayDone{Date: today.Format("2006-01-02"), Slots: doneStarts, At: now.Format(time.RFC3339)}
	}
	var doneStarts []string
	if doneOut != nil {
		doneStarts = doneOut.Slots
	}
	var best time.Time
	have := false
	if hit, ok, herr := NextExcludingDone(newSpec, tzName, now, &DayDone{Date: today.Format("2006-01-02"), Slots: doneStarts}, pick); herr != nil {
		return time.Time{}, false, nil, herr
	} else if ok {
		best, have = hit.When, true
	}
	if dailyOld && wasEnabled && oldNextDue != nil {
		if dueKept {
			best, have = *oldNextDue, true
		} else if nh, found, _ := SlotAt(newSpec, tzName, *oldNextDue); found {
			idx := slotIndex(newSlots, nh.Slot)
			unchanged := false
			if idx >= 0 {
				for _, os := range oldSlots {
					if sameStartEnd(os, newSlots[idx]) {
						unchanged = true
						break
					}
				}
			}
			if idx >= 0 && unchanged && !(doneNew[idx] && localDate(*oldNextDue, loc).Equal(today)) {
				if !have {
					best, have = *oldNextDue, true
				} else {
					sameSlotHit := false
					if ch, cok, _ := SlotAt(newSpec, tzName, best); cok && slotIndex(newSlots, ch.Slot) == idx && localDate(best, loc).Equal(localDate(*oldNextDue, loc)) {
						sameSlotHit = true
					}
					if sameSlotHit || oldNextDue.Before(best) {
						best = *oldNextDue
					}
				}
			}
		}
	}
	return best, have, doneOut, nil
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
