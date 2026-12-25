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
			u2 := m + 5 + rng.IntN(25)
			if u2 > 1439 {
				u2 = 1439
			}
			until := fmt.Sprintf("%02d:%02d", u2/60, u2%60)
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
	switch rng.IntN(10) {
	case 0, 1:
		spec.Holidays = "skip"
	case 2:
		if spec.Mode == "daily" {
			spec.Holidays = "only"
		} else {
			spec.Holidays = "skip"
		}
	}
	return spec
}

type simEvent struct {
	at   time.Time
	kind string
	late bool
}

func TestSameDayEditsPropertyNoRepeatNoLoss(t *testing.T) {
	loc := taipeiLoc(t)
	dayStart := time.Date(2026, 12, 24, 0, 0, 0, 0, loc)
	today := localDate(dayStart, loc)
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
		mappedOK := make([]bool, len(cur.Slots))
		for i := range lastMapped {
			lastMapped[i] = dayStart
			mappedOK[i] = specDayAllowed(cur, dayStart)
		}
		ranIDs := map[int]bool{}
		var occurrences []RanOccurrence
		var stored *DayDone
		pendingDueID := -1
		var pendingDueWhen time.Time
		var pendingDueLabel string
		var deferDueUntil time.Time
		enabled := true
		hit, okHo, err := NextExcludingDone(cur, "Asia/Taipei", dayStart, stored, pickLo)
		if err != nil {
			t.Fatal(err)
		}
		var events []simEvent
		{
			n := rng.IntN(9)
			mins := make([]int, 0, n)
			for i := 0; i < n; i++ {
				mins = append(mins, rng.IntN(1380))
			}
			slices.Sort(mins)
			en := true
			for _, m := range mins {
				kind := "edit"
				if en && rng.IntN(5) == 0 {
					kind = "disable"
					en = false
				} else if !en && rng.IntN(2) == 0 {
					kind = "enable"
					en = true
				}
				events = append(events, simEvent{at: dayStart.Add(time.Duration(m) * time.Minute), kind: kind, late: rng.IntN(3) == 0})
			}
		}
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("seed %d: %s (spec %+v ident=%v ran=%v stored=%+v enabled=%v hit=%v ok=%v events=%v)", seed, fmt.Sprintf(format, args...), cur, ident, ranIDs, stored, enabled, hit.When, okHo, events)
		}
		var disabledFor [][2]time.Time
		var disabledSince time.Time
		todayAllowed := func(spec Spec) bool { return spec.Holidays != "only" }
		remap := func(nxt Spec, at time.Time, extraDone int) (newIdent []int, newMapped []time.Time, newOK []bool, wantDone []string) {
			curSlots := slotList(cur.Time, cur.Slots)
			newSlots := slotList(nxt.Time, nxt.Slots)
			doneOld := map[int]bool{}
			for i, id := range ident {
				if id >= 0 && (ranIDs[id] || id == pendingDueID) {
					doneOld[i] = true
				}
			}
			if extraDone >= 0 {
				doneOld[extraDone] = true
			}
			_, oldFromNew := oracleMap(curSlots, newSlots, doneOld)
			newIdent = make([]int, len(newSlots))
			newMapped = make([]time.Time, len(newSlots))
			newOK = make([]bool, len(newSlots))
			for j := range newSlots {
				newMapped[j] = at
				newOK[j] = specDayAllowed(nxt, localDate(at, loc))
				if oi, mapped := oldFromNew[j]; mapped {
					newIdent[j] = ident[oi]
					if doneOld[oi] {
						wantDone = append(wantDone, newSlots[j].Time)
					}
				} else {
					newIdent[j] = nextID
					nextID++
				}
			}
			return newIdent, newMapped, newOK, wantDone
		}
		checkDone := func(doneOut *DayDone, want []string, what string) {
			var got []string
			if doneOut != nil {
				got = doneOut.Slots
			}
			if !slices.Equal(got, want) {
				fail("%s day_done: got %v want %v", what, got, want)
			}
		}
		flushDue := func(at time.Time) {
			if pendingDueID < 0 {
				return
			}
			if ranIDs[pendingDueID] {
				fail("identity %d ran twice (deferred due run at %v)", pendingDueID, pendingDueWhen)
			}
			ranIDs[pendingDueID] = true
			occurrences = append(occurrences, RanOccurrence{When: pendingDueWhen, Label: pendingDueLabel, CreatedAt: at})
			pendingDueID = -1
			after := at
			floor := pendingDueWhen.Add(time.Millisecond)
			if sh, found, _ := SlotAt(cur, "Asia/Taipei", pendingDueWhen); found {
				floor = sh.End.Add(time.Millisecond)
			}
			if floor.After(after) {
				after = floor
			}
			var herr error
			hit, okHo, herr = NextExcludingDone(cur, "Asia/Taipei", after, stored, pickLo)
			if herr != nil {
				fail("advance after deferred due: %v", herr)
			}
		}
		processDue := func(at time.Time, oldSpec Spec, oldIdent []int, oldNextDue *time.Time) {
			if pendingDueID >= 0 || !okHo || hit.When.After(at) {
				return
			}
			dueID := -1
			dueLabel := ""
			if oldNextDue != nil {
				if oh, found, _ := SlotAt(oldSpec, "Asia/Taipei", *oldNextDue); found {
					oi := slotIndex(slotList(oldSpec.Time, oldSpec.Slots), oh.Slot)
					if oi >= 0 {
						dueID = oldIdent[oi]
						dueLabel = oh.Slot.Label
					}
				}
			}
			if dueID < 0 {
				fail("due run at %v has no old slot", hit.When)
			}
			if len(events) > 0 && events[0].kind == "edit" {
				pendingDueID = dueID
				pendingDueWhen = hit.When
				pendingDueLabel = dueLabel
				deferDueUntil = events[0].at.Add(time.Second)
				return
			}
			if ranIDs[dueID] {
				fail("identity %d ran twice (due run at %v)", dueID, hit.When)
			}
			ranIDs[dueID] = true
			occurrences = append(occurrences, RanOccurrence{When: hit.When, Label: dueLabel, CreatedAt: at})
			after := at
			floor := hit.When.Add(time.Millisecond)
			if sh, found, _ := SlotAt(cur, "Asia/Taipei", hit.When); found {
				floor = sh.End.Add(time.Millisecond)
			}
			if floor.After(after) {
				after = floor
			}
			var herr error
			hit, okHo, herr = NextExcludingDone(cur, "Asia/Taipei", after, stored, pickLo)
			if herr != nil {
				fail("advance after due: %v", herr)
			}
		}
		for guard := 0; guard < 1000; guard++ {
			var ev *simEvent
			if len(events) > 0 {
				ev = &events[0]
			}
			if pendingDueID >= 0 && !(ev != nil && ev.kind == "edit" && ev.at.Before(deferDueUntil)) {
				flushDue(deferDueUntil)
				continue
			}
			runReady := enabled && okHo
			runToday := runReady && pendingDueID < 0 && todayAllowed(cur) && localDate(hit.When, loc).Equal(today)
			if ev != nil && (!runReady || !ev.at.After(hit.When) || (ev.late && enabled && okHo) || (pendingDueID >= 0 && ev.kind == "edit" && ev.at.Before(deferDueUntil))) {
				events = events[1:]
				at := ev.at
				var oldNextDue *time.Time
				if okHo {
					v := hit.When
					oldNextDue = &v
				}
				switch ev.kind {
				case "disable":
					pendingDueID = -1
					doneOut, derr := DoneAfterEdit(cur, cur, "Asia/Taipei", "Asia/Taipei", at, oldNextDue, true, stored, occurrences)
					if derr != nil {
						fail("disable: %v", derr)
					}
					slotsNow := slotList(cur.Time, cur.Slots)
					var want []string
					for i, id := range ident {
						if id >= 0 && ranIDs[id] {
							want = append(want, slotsNow[i].Time)
						}
					}
					checkDone(doneOut, want, "disable")
					stored = doneOut
					enabled = false
					disabledSince = at
				case "enable":
					curSlots := cur
					oldIdent := ident
					nextT, found, doneOut, nerr := NextAfterEdit(cur, cur, "Asia/Taipei", "Asia/Taipei", at, oldNextDue, false, stored, occurrences, pickLo)
					if nerr != nil {
						fail("enable: %v", nerr)
					}
					_, _, _, want := remap(cur, at, -1)
					checkDone(doneOut, want, "enable")
					stored = doneOut
					enabled = true
					disabledFor = append(disabledFor, [2]time.Time{disabledSince, at})
					if found {
						hit, okHo = Hit{When: nextT}, true
					} else {
						okHo = false
					}
					processDue(at, curSlots, oldIdent, oldNextDue)
				default:
					nxt := randSpec(rng)
					oldSpec := cur
					oldIdent := ident
					extraDone := -1
					if enabled && oldNextDue != nil && !oldNextDue.After(at) && todayAllowed(nxt) {
						if oh, foundOh, _ := SlotAt(cur, "Asia/Taipei", *oldNextDue); foundOh {
							if oi := slotIndex(slotList(cur.Time, cur.Slots), oh.Slot); oi >= 0 && !ranIDs[ident[oi]] {
								extraDone = oi
							}
						}
					}
					ni, nm, nok, want := remap(nxt, at, extraDone)
					if enabled {
						nextT, found, doneOut, nerr := NextAfterEdit(cur, nxt, "Asia/Taipei", "Asia/Taipei", at, oldNextDue, true, stored, occurrences, pickLo)
						if nerr != nil {
							fail("edit: %v", nerr)
						}
						if extraDone >= 0 && (!found || !nextT.Equal(*oldNextDue)) {
							fail("overdue run lost: want next=%v got found=%v next=%v", *oldNextDue, found, nextT)
						}
						if pendingDueID >= 0 && (!found || !nextT.Equal(*oldNextDue)) {
							fail("pending due lost at edit: want next=%v got found=%v next=%v", *oldNextDue, found, nextT)
						}
						checkDone(doneOut, want, "edit")
						stored = doneOut
						hit, okHo = Hit{When: nextT}, found
						cur, ident, lastMapped, mappedOK = nxt, ni, nm, nok
						processDue(at, oldSpec, oldIdent, oldNextDue)
					} else {
						doneOut, derr := DoneAfterEdit(cur, nxt, "Asia/Taipei", "Asia/Taipei", at, oldNextDue, false, stored, occurrences)
						if derr != nil {
							fail("disabled edit: %v", derr)
						}
						checkDone(doneOut, want, "disabled edit")
						stored = doneOut
						cur, ident, lastMapped, mappedOK = nxt, ni, nm, nok
					}
				}
				continue
			}
			if runToday {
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
				occurrences = append(occurrences, RanOccurrence{When: hit.When, Label: sh.Slot.Label, CreatedAt: hit.When})
				after := sh.End.Add(time.Millisecond)
				if hit.When.After(after) {
					after = hit.When
				}
				var herr error
				hit, okHo, herr = NextExcludingDone(cur, "Asia/Taipei", after, stored, pickLo)
				if herr != nil {
					fail("advance: %v", herr)
				}
				continue
			}
			if ev != nil {
				continue
			}
			break
		}
		if enabled && todayAllowed(cur) {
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
				wasDisabled := false
				for _, iv := range disabledFor {
					if !endT.Before(iv[0]) && !endT.After(iv[1]) {
						wasDisabled = true
					}
				}
				if endT.After(lastMapped[j]) && !wasDisabled && mappedOK[j] {
					fail("lost slot: identity %d slot %+v mapped at %v ends %v never ran", id, s, lastMapped[j], endT)
				}
			}
		}
	}
}
