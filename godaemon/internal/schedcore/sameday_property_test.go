package schedcore

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func oracleTod(s Slot) time.Duration {
	d, err := parseTOD(s.Time)
	if err != nil {
		return 0
	}
	return d
}

func oracleSameTOD(a, b string) bool {
	da, ea := parseTOD(a)
	db, eb := parseTOD(b)
	if ea != nil || eb != nil {
		return a == b
	}
	return da == db
}

func oracleMap(oldSlots, newSlots []Slot, doneOld map[int]bool) (newFromOld map[int]int, oldFromNew map[int]int) {
	pairedOld := map[int]int{}
	pairedNew := map[int]bool{}
	pair := func(i, j int) {
		pairedOld[i] = j
		pairedNew[j] = true
	}
	oldLC := map[string]int{}
	for _, s := range oldSlots {
		if s.Label != "" {
			oldLC[s.Label]++
		}
	}
	newLC := map[string]int{}
	for _, s := range newSlots {
		if s.Label != "" {
			newLC[s.Label]++
		}
	}
	for i, s := range oldSlots {
		if s.Label == "" || oldLC[s.Label] != 1 || newLC[s.Label] != 1 {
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
		if _, ok := pairedOld[i]; ok {
			continue
		}
		for j, ns := range newSlots {
			if !pairedNew[j] && oracleSameTOD(s.Time, ns.Time) {
				pair(i, j)
				break
			}
		}
	}
	oldFromNew = map[int]int{}
	for i, j := range pairedOld {
		oldFromNew[j] = i
	}
	var rest []int
	for i := range oldSlots {
		if _, ok := pairedOld[i]; doneOld[i] && !ok {
			rest = append(rest, i)
		}
	}
	slices.SortFunc(rest, func(a, b int) int {
		da, db := oracleTod(oldSlots[a]), oracleTod(oldSlots[b])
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
		da, db := oracleTod(newSlots[a]), oracleTod(newSlots[b])
		if da != db {
			if da < db {
				return -1
			}
			return 1
		}
		return a - b
	})
	for _, i := range rest {
		if len(pool) == 0 {
			break
		}
		tod := oracleTod(oldSlots[i])
		bestPos := 0
		bestDiff := oracleTod(newSlots[pool[0]]) - tod
		if bestDiff < 0 {
			bestDiff = -bestDiff
		}
		for pos := 1; pos < len(pool); pos++ {
			d := oracleTod(newSlots[pool[pos]]) - tod
			if d < 0 {
				d = -d
			}
			if d < bestDiff {
				bestDiff = d
				bestPos = pos
			}
		}
		pair(i, pool[bestPos])
		oldFromNew[pool[bestPos]] = i
		pool = append(pool[:bestPos], pool[bestPos+1:]...)
	}
	return pairedOld, oldFromNew
}

func randSpec(rng *rand.Rand) Spec {
	n := 1 + rng.IntN(4)
	used := map[int]bool{}
	var slots []Slot
	for len(slots) < n {
		m := rng.IntN(288) * 5
		if used[m] {
			continue
		}
		used[m] = true
		start := fmt.Sprintf("%02d:%02d", m/60, m%60)
		slot := Slot{Time: start}
		switch rng.IntN(5) {
		case 0:
			slot.Label = "A"
		case 1:
			slot.Label = "B"
		}
		if rng.IntN(3) == 0 && m+30 <= 1439 {
			until := fmt.Sprintf("%02d:%02d", (m+5+rng.IntN(25))/60, (m+5+rng.IntN(25))%60)
			u2 := m + 5 + rng.IntN(25)
			if u2 > 1439 {
				u2 = 1439
			}
			until = fmt.Sprintf("%02d:%02d", u2/60, u2%60)
			slot.Until = &until
		}
		slots = append(slots, slot)
	}
	slices.SortFunc(slots, func(a, b Slot) int {
		if oracleTod(a) < oracleTod(b) {
			return -1
		}
		return 1
	})
	spec := Spec{Mode: "daily", Slots: slots}
	if rng.IntN(2) == 0 {
		spec.Mode = "weekly"
		wd := []uint8{3}
		for d := uint8(0); d < 7; d++ {
			if d != 3 && rng.IntN(3) == 0 {
				wd = append(wd, d)
			}
		}
		spec.Weekdays = wd
	}
	return spec
}

func TestSameDayEditsPropertyNoRepeatNoLoss(t *testing.T) {
	loc := taipeiLoc(t)
	dayStart := time.Date(2026, 12, 24, 0, 0, 0, 0, loc)
	for seed := int64(0); seed < 200; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed*7919+13)))
		cur := randSpec(rng)
		ident := make([]int, len(cur.Slots))
		nextID := 0
		for i := range ident {
			ident[i] = nextID
			nextID++
		}
		lastMapped := make([]time.Time, len(cur.Slots))
		for i := range lastMapped {
			lastMapped[i] = dayStart
		}
		ranIDs := map[int]bool{}
		var occurrences []RanOccurrence
		var stored *DayDone
		hit, okHo, err := NextExcludingDone(cur, "Asia/Taipei", dayStart, stored, pickLo)
		if err != nil {
			t.Fatal(err)
		}
		var editMins []int
		for i, n := 0, rng.IntN(7); i < n; i++ {
			editMins = append(editMins, rng.IntN(1380))
		}
		slices.Sort(editMins)
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("seed %d: %s (spec %+v)", seed, fmt.Sprintf(format, args...), cur)
		}
		for guard := 0; guard < 500; guard++ {
			runToday := okHo && localDate(hit.When, loc).Equal(localDate(dayStart, loc))
			if len(editMins) > 0 {
				editT := dayStart.Add(time.Duration(editMins[0]) * time.Minute)
				if !runToday || !editT.After(hit.When) {
					editMins = editMins[1:]
					curSlots := slotList(cur.Time, cur.Slots)
					nxt := randSpec(rng)
					newSlots := slotList(nxt.Time, nxt.Slots)
					doneOld := map[int]bool{}
					for i, id := range ident {
						if id >= 0 && ranIDs[id] {
							doneOld[i] = true
						}
					}
					_, oldFromNew := oracleMap(curSlots, newSlots, doneOld)
					var oldNextDue *time.Time
					if okHo {
						v := hit.When
						oldNextDue = &v
					}
					nextT, found, doneOut, nerr := NextAfterEdit(cur, nxt, "Asia/Taipei", "Asia/Taipei", editT, oldNextDue, true, stored, occurrences, pickLo)
					if nerr != nil {
						fail("edit: %v", nerr)
					}
					var wantDone []string
					newIdent := make([]int, len(newSlots))
					newMapped := make([]time.Time, len(newSlots))
					for j := range newSlots {
						newMapped[j] = editT
						if oi, mapped := oldFromNew[j]; mapped {
							newIdent[j] = ident[oi]
							if ranIDs[ident[oi]] {
								wantDone = append(wantDone, newSlots[j].Time)
							}
						} else {
							newIdent[j] = nextID
							nextID++
						}
					}
					var gotDone []string
					if doneOut != nil {
						gotDone = doneOut.Slots
					}
					if !slices.Equal(gotDone, wantDone) {
						fail("day_done after edit at %v: got %v want %v cur=%+v ident=%v ran=%v stored=%+v occ=%v oldNextDue=%v new=%+v", editT, gotDone, wantDone, cur, ident, ranIDs, stored, occurrences, oldNextDue, nxt)
					}
					stored = doneOut
					cur, ident, lastMapped = nxt, newIdent, newMapped
					if found {
						hit, okHo = Hit{When: nextT}, true
					} else {
						okHo = false
					}
					continue
				}
			}
			if !runToday {
				break
			}
			sh, found, serr := SlotAt(cur, "Asia/Taipei", hit.When)
			if serr != nil || !found {
				fail("run at %v: SlotAt found=%v err=%v", hit.When, found, serr)
			}
			slotsNow := slotList(cur.Time, cur.Slots)
			idx := slotIndex(slotsNow, sh.Slot)
			if idx < 0 {
				fail("run at %v: slot not in spec", hit.When)
			}
			id := ident[idx]
			if id >= 0 && ranIDs[id] {
				fail("identity %d ran twice (again at %v slot %+v)", id, hit.When, sh.Slot)
			}
			if id >= 0 {
				ranIDs[id] = true
			}
			occurrences = append(occurrences, RanOccurrence{When: hit.When, Label: sh.Slot.Label})
			after := hit.When
			if sh.End.After(after) {
				after = sh.End
			}
			after = after.Add(time.Millisecond)
			hit, okHo, err = NextExcludingDone(cur, "Asia/Taipei", after, stored, pickLo)
			if err != nil {
				fail("advance: %v", err)
			}
		}
		slotsNow := slotList(cur.Time, cur.Slots)
		for j, s := range slotsNow {
			id := ident[j]
			if id < 0 || ranIDs[id] {
				continue
			}
			endMins := int(oracleTod(s) / time.Minute)
			if s.Until != nil {
				if d, err := parseTOD(*s.Until); err == nil {
					endMins = int(d / time.Minute)
				}
			}
			endT := dayStart.Add(time.Duration(endMins) * time.Minute)
			if endT.After(lastMapped[j]) {
				fail("lost slot: identity %d slot %+v mapped at %v ends %v never ran", id, s, lastMapped[j], endT)
			}
		}
	}
}
