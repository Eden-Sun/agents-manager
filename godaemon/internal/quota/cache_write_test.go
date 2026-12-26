package quota

import (
	"encoding/json"
	"testing"
	"time"
)

func withHit(at string) Quota {
	return Quota{
		FiveHour:  &Window{UsedPct: 40, ResetsAt: strp("2026-10-21T05:00:00Z")},
		SevenDay:  &Window{UsedPct: 100, ResetsAt: strp("2026-10-26T23:42:00Z")},
		LimitHit:  &LimitHit{Message: "You hit your weekly limit.", Until: strp("2026-10-26T23:42:00Z"), At: at, Bucket: sp("seven_day")},
		Plan:      strp("super"),
		UpdatedAt: "2026-10-20T00:17:12Z",
		Source:    "grok-limit-hit",
		Account:   strp("acct"),
		Host:      LocalHost,
	}
}

func quotaWithHit() Quota {
	return Quota{
		LimitHit: &LimitHit{
			Message: "You've hit your usage limit",
			Until:   strp(stampAt(clock().Add(7 * 24 * time.Hour))),
			At:      NowString(),
			Bucket:  sp("seven_day"),
		},
		UpdatedAt: NowString(),
		Source:    "test",
		Host:      LocalHost,
	}
}

func seedQuota(e *testEnv, base string, q Quota) string {
	key := QuotaKey(LocalHost, base)
	putQuota(e.s, key, q)
	return key
}

func markedAt(s *Store, key string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.clearedAt[s.clearedKey(key)]
	return v, ok
}

func TestClearingALimitHitSerializesBehindAnInFlightCacheSnapshot(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	base := "codex:cache-write-race-unit"
	key := QuotaKey(LocalHost, base)
	beforeClear := quotaWithHit()
	putQuota(s, key, beforeClear)
	s.persist(key, beforeClear)

	aWrite := s.writes.Lock(key)
	aSnapshot := e.get(t, key)
	done := make(chan struct{})
	go func() {
		s.ClearLimitHit(LocalHost, base)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("clear must wait until the older snapshot write releases its key lock")
	case <-time.After(50 * time.Millisecond):
	}
	check(t, e.get(t, key).LimitHit != nil, "clear cannot mutate memory ahead of the older write")
	s.persist(key, aSnapshot)
	aWrite()
	<-done

	check(t, e.get(t, key).LimitHit == nil, "清除已更新記憶體狀態")
	older := aSnapshot
	older.UpdatedAt = stampAt(clock().Add(-time.Minute))
	s.cache.Save(t.Context(), key, mustMarshal(t, older), older.UpdatedAt)
	raw, _ := dbRow(t, e.db, key)
	var cached Quota
	if err := json.Unmarshal([]byte(raw), &cached); err != nil {
		t.Fatal(err)
	}
	check(t, cached.LimitHit == nil, "較舊讀數不能覆蓋清除後的快取")

	s.mu.Lock()
	delete(s.quotas, key)
	s.mu.Unlock()
	equal(t, e.loadCache(t, s), 1, "載入快取一筆")
	check(t, e.get(t, key).LimitHit == nil, "重載快取不能復活撞限")
}

func mustMarshal(t *testing.T, q Quota) string {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAnOlderHitIsClearedAndOnlyTheLimitFieldChanges(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	key := seedQuota(e, "grok:older-clears", withHit("2026-10-20T00:17:11.218Z"))
	before := e.get(t, key)
	success := utc(t, "2026-10-21T00:10:00Z")

	check(t, s.ClearLimitHitIfOlderThan(LocalHost, "grok:older-clears", success), "早於成功送達的撞限要清掉")

	after := e.get(t, key)
	check(t, after.LimitHit == nil, "早於成功送達的撞限要清掉")
	equal(t, after.FiveHour, before.FiveHour, "清撞限不動 5h 窗")
	equal(t, after.SevenDay, before.SevenDay, "清撞限不動 7d 窗（28% 讀數也不拿來清）")
	equal(t, after.Plan, before.Plan, "方案")
	equal(t, after.UpdatedAt, before.UpdatedAt, "清撞限不改讀數時間")
	equal(t, after.Source, before.Source, "來源")
	equal(t, after.Account, before.Account, "帳號")
	at, ok := markedAt(s, key)
	check(t, ok && at.Equal(success), "cleared_at 取成功送達時間")
	check(t, dbLimitHit(t, e.db, key) == nil, "清除要寫進快取")
}

func TestAnEqualOrLaterHitIsKeptAndClearedAtIsNotTouched(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	success := utc(t, "2026-10-21T00:10:00Z")

	equalKey := seedQuota(e, "grok:equal-kept", withHit("2026-10-21T00:10:00.000Z"))
	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:equal-kept", success), "相等不清")
	check(t, e.get(t, equalKey).LimitHit != nil, "相等的撞限保留")
	_, ok := markedAt(s, equalKey)
	check(t, !ok, "沒清掉就不寫 cleared_at")

	laterKey := seedQuota(e, "grok:later-kept", withHit("2026-10-21T00:30:00Z"))
	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:later-kept", success), "較新的撞限不清")
	check(t, e.get(t, laterKey).LimitHit != nil, "較新的撞限保留")
	_, ok = markedAt(s, laterKey)
	check(t, !ok, "沒清掉就不寫 cleared_at")
}

func TestNoHitOrAnUnreadableTimeChangesNothing(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	success := utc(t, "2026-10-21T00:10:00Z")

	noHit := withHit("2026-10-20T00:17:11Z")
	noHit.LimitHit = nil
	key := seedQuota(e, "grok:no-hit", noHit)
	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:no-hit", success), "沒有撞限不清")
	equal(t, e.get(t, key), noHit, "沒有撞限：不動任何欄位")
	_, ok := markedAt(s, key)
	check(t, !ok, "沒有撞限：不寫 cleared_at")

	bad := seedQuota(e, "grok:bad-at", withHit("not-a-time"))
	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:bad-at", success), "撞限時間解不開：不清")
	check(t, e.get(t, bad).LimitHit != nil, "撞限時間解不開：保留")
	_, ok = markedAt(s, bad)
	check(t, !ok, "撞限時間解不開：不寫 cleared_at")

	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:never-read", success), "沒有這一格的讀數")
}

func TestTheComparisonIsByInstantNotByText(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	seedQuota(e, "grok:offset-equal", withHit("2026-10-20T02:17:11.218+02:00"))
	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:offset-equal", utc(t, "2026-10-20T00:17:11.218Z")), "+02:00 的同一時刻要當相等")

	earlier := seedQuota(e, "grok:offset-earlier", withHit("2026-10-20T08:00:00+09:00"))
	check(t, s.ClearLimitHitIfOlderThan(LocalHost, "grok:offset-earlier", utc(t, "2026-10-20T00:00:00Z")), "應按時刻比，不按字串")
	check(t, e.get(t, earlier).LimitHit == nil, "應按時刻比，不按字串：清掉")

	seedQuota(e, "grok:precision", withHit("2026-10-20T00:17:11.2185Z"))
	check(t, !s.ClearLimitHitIfOlderThan(LocalHost, "grok:precision", utc(t, "2026-10-20T00:17:11.218Z")), "較晚的小數不能被當成更早")
}

func TestClearedAtNeverMovesBackwards(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	base := "grok:monotone"
	key := seedQuota(e, base, withHit("2026-10-20T00:17:11Z"))
	late := utc(t, "2026-10-21T12:00:00Z")
	check(t, s.ClearLimitHitIfOlderThan(LocalHost, base, late), "第一次清掉")
	at, ok := markedAt(s, key)
	check(t, ok && at.Equal(late), "cleared_at 記下 late")

	earlier := utc(t, "2026-10-21T06:00:00Z")
	putQuota(s, key, withHit("2026-10-21T01:00:00Z"))
	check(t, s.ClearLimitHitIfOlderThan(LocalHost, base, earlier), "第二次清掉")
	at, ok = markedAt(s, key)
	check(t, ok && at.Equal(late), "cleared_at 只能往後推，不能倒退")
}

func TestANewerHitWrittenUnderTheLockIsNotClearedByAnOlderSuccess(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	base := "grok:race-newer-hit"
	key := seedQuota(e, base, withHit("2026-10-20T00:17:11Z"))
	success := utc(t, "2026-10-21T00:10:00Z")

	writerLock := s.writes.Lock(key)
	newer := withHit("2026-10-21T00:20:00Z")
	newer.Source = "race-writer"
	putQuota(s, key, newer)

	result := make(chan bool, 1)
	go func() {
		result <- s.ClearLimitHitIfOlderThan(LocalHost, base, success)
	}()
	select {
	case <-result:
		t.Fatal("判斷必須排在寫入端的鎖後面，不能在鎖外先讀到舊撞限")
	case <-time.After(50 * time.Millisecond):
	}
	writerLock()

	check(t, !<-result, "鎖內看到的是較新的撞限，不能清")
	equal(t, e.get(t, key), newer, "新撞限與其他欄位原樣保留")
	_, ok := markedAt(s, key)
	check(t, !ok, "沒清掉就不推 cleared_at")
}

func TestASnapshotCopiedUnderTheLockCannotResurrectAClearedHit(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	base := "grok:snapshot-under-lock"
	key := seedQuota(e, base, withHit("2026-10-20T00:17:11Z"))
	seeded := e.get(t, key)
	s.persist(key, seeded)
	success := utc(t, "2026-10-21T00:10:00Z")

	writerLock := s.writes.Lock(key)
	snapshot := e.get(t, key)
	result := make(chan bool, 1)
	go func() {
		result <- s.ClearLimitHitIfOlderThan(LocalHost, base, success)
	}()
	select {
	case <-result:
		t.Fatal("清除必須等寫入端的鎖")
	case <-time.After(50 * time.Millisecond):
	}
	s.persist(key, snapshot)
	writerLock()

	check(t, <-result, "舊撞限早於成功送達，要清")
	check(t, e.get(t, key).LimitHit == nil, "記憶體已清")
	raw, updated := dbRow(t, e.db, key)
	_ = updated
	var inDB Quota
	if err := json.Unmarshal([]byte(raw), &inDB); err != nil {
		t.Fatal(err)
	}
	check(t, inDB.LimitHit == nil, "DB 已清")
	equal(t, e.emits.Load(), int64(1), "清掉時只發一次 quota_updated")

	older := snapshot
	older.UpdatedAt = stampAt(utc(t, "2026-10-20T00:10:00Z"))
	s.cache.Save(t.Context(), key, mustMarshal(t, older), older.UpdatedAt)
	check(t, dbLimitHit(t, e.db, key) == nil, "較舊讀數晚到的持久化要被拒，撞限不能寫回 DB")

	s.mu.Lock()
	delete(s.quotas, key)
	s.mu.Unlock()
	equal(t, e.loadCache(t, s), 1, "載入快取一筆")
	check(t, e.get(t, key).LimitHit == nil, "重載快取不能復活撞限")
}

func TestACallThatClearsNothingHasNoSideEffects(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	success := utc(t, "2026-10-21T00:10:00Z")
	noHit := withHit("2026-10-20T00:17:11Z")
	noHit.LimitHit = nil
	cases := []struct {
		base string
		q    Quota
	}{
		{"grok:fx-no-hit", noHit},
		{"grok:fx-equal", withHit("2026-10-21T00:10:00.000Z")},
		{"grok:fx-later", withHit("2026-10-21T00:30:00Z")},
		{"grok:fx-bad-at", withHit("not-a-time")},
	}
	for _, c := range cases {
		key := seedQuota(e, c.base, c.q)
		if _, err := e.db.Exec("INSERT OR REPLACE INTO quota_cache (key, quota_json, updated_at) VALUES (?, 'SENTINEL', 'SENTINEL')", key); err != nil {
			t.Fatal(err)
		}
		emitsBefore := e.emits.Load()

		check(t, !s.ClearLimitHitIfOlderThan(LocalHost, c.base, success), c.base+" 不該清")

		equal(t, e.emits.Load(), emitsBefore, c.base+" 不該 emit")
		raw, updated := dbRow(t, e.db, key)
		equal(t, [2]string{raw, updated}, [2]string{"SENTINEL", "SENTINEL"}, c.base+" 不該寫 DB")
		equal(t, e.get(t, key), c.q, c.base+" 不改記憶體")
		_, ok := markedAt(s, key)
		check(t, !ok, c.base+" 不寫 cleared_at")
	}
}

func TestClearedLimitHitPersistsEvenWhenCacheRowHasNewerTimestamp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		base  string
		clear func(s *Store, base string)
	}{
		{
			name: "ClearLimitHit",
			base: "grok:clear-newer-cache",
			clear: func(s *Store, base string) {
				s.ClearLimitHit(LocalHost, base)
			},
		},
		{
			name: "ClearLimitHitIfOlderThan",
			base: "grok:clear-older-newer-cache",
			clear: func(s *Store, base string) {
				if !s.ClearLimitHitIfOlderThan(LocalHost, base, utc(t, "2026-10-21T00:10:00Z")) {
					t.Fatal("expected ClearLimitHitIfOlderThan to clear")
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			s := e.s
			older := withHit("2026-10-20T00:17:11.000Z")
			older.UpdatedAt = "2026-10-20T00:17:11.000Z"
			key := seedQuota(e, tc.base, older)

			newerOnDisk := older.Clone()
			newerOnDisk.UpdatedAt = "2026-10-20T00:25:00.000Z"
			if err := s.cache.Save(t.Context(), key, mustMarshal(t, newerOnDisk), newerOnDisk.UpdatedAt); err != nil {
				t.Fatal(err)
			}

			tc.clear(s, tc.base)
			check(t, dbLimitHit(t, e.db, key) == nil, "cleared limit hit must be persisted even when cache row has newer updated_at")

			s.mu.Lock()
			delete(s.quotas, key)
			s.mu.Unlock()
			equal(t, e.loadCache(t, s), 1, "reload cache")
			check(t, e.get(t, key).LimitHit == nil, "cleared limit hit must not return after restart")
		})
	}
}
