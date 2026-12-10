package quota

import "testing"

func i64p(n int64) *int64 { return &n }

func TestParsesOnlyRefreshTokenExpiresAtAndIgnoresMissing(t *testing.T) {
	t.Parallel()
	raw := `{"claudeAiOauth":{"accessToken":"sk-ant-secret","refreshToken":"rt-secret","expiresAt":1700000000000,"refreshTokenExpiresAt":1795363200000}}`
	if ms, ok := ParseRefreshTokenExpiresAt(raw); !ok || ms != 1795363200000 {
		t.Fatalf("got %d %v", ms, ok)
	}
	for _, bad := range []string{
		`{"claudeAiOauth":{"expiresAt":1700000000000}}`,
		`not json`,
		`{"claudeAiOauth":{"refreshTokenExpiresAt":0}}`,
		`{"claudeAiOauth":{"refreshTokenExpiresAt":-5}}`,
		`{"claudeAiOauth":{"refreshTokenExpiresAt":"1795363200000"}}`,
	} {
		if ms, ok := ParseRefreshTokenExpiresAt(bad); ok {
			t.Fatalf("%s: got %d, want none", bad, ms)
		}
	}
	if ms, ok := ParseRefreshTokenExpiresAt(`{"claudeAiOauth":{"refreshTokenExpiresAt":1795363200000.0}}`); !ok || ms != 1795363200000 {
		t.Fatalf("float form: got %d %v", ms, ok)
	}
}

func TestStagesMatchThreeDaysOneDayAndExpiredThresholds(t *testing.T) {
	t.Parallel()
	now := int64(1_700_000_000_000)
	cases := []struct {
		exp  int64
		want ExpiryStage
		ok   bool
	}{
		{now + 4*dayMS, 0, false},
		{now + threeDaysMS, 0, false},
		{now + threeDaysMS - 1, ExpiryThreeDays, true},
		{now + dayMS, ExpiryThreeDays, true},
		{now + dayMS - 1, ExpiryOneDay, true},
		{now + 1, ExpiryOneDay, true},
		{now, ExpiryExpired, true},
		{now - 10_000, ExpiryExpired, true},
	}
	for _, c := range cases {
		got, ok := ExpiryStageOf(c.exp, now)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("ExpiryStageOf(%d) = %v %v, want %v %v", c.exp, got, ok, c.want, c.ok)
		}
	}
}

func TestExpiryPollCadence(t *testing.T) {
	t.Parallel()
	if ExpiryPollLocal.Seconds() != 55 || ExpiryPollRemote.Minutes() != 5 {
		t.Fatal("poll cadence changed")
	}
}

func TestRemoteBatchOutputHandlesKeepSetAndNone(t *testing.T) {
	t.Parallel()
	dirs := map[string]string{"cc0": "/home/u/.claude", "cc1": "/home/u/.claude-1", "cc2": "/home/u/.claude-2"}
	prev := map[string]AccountCredCache{
		"cc0": {Mtime: sp("100"), ExpiresAt: i64p(1_795_000_000_000)},
		"cc1": {Mtime: sp("200"), ExpiresAt: i64p(1_795_000_000_000)},
	}
	out := "cc0\t100\tKEEP\ncc1\t250\tSET\t1796000000000\ncc2\t\tNONE\n"
	parsed, ok := ParseRemoteBatchOutput(out, dirs, prev)
	if !ok {
		t.Fatal("complete output must parse")
	}
	if *parsed["cc0"].ExpiresAt != 1_795_000_000_000 {
		t.Fatal("KEEP must take the cached expiry")
	}
	if *parsed["cc1"].Mtime != "250" || *parsed["cc1"].ExpiresAt != 1_796_000_000_000 {
		t.Fatalf("SET: %+v", parsed["cc1"])
	}
	if parsed["cc2"].Mtime != nil || parsed["cc2"].ExpiresAt != nil {
		t.Fatalf("NONE: %+v", parsed["cc2"])
	}
	if _, ok := ParseRemoteBatchOutput("cc0\t100\tKEEP\n", dirs, prev); ok {
		t.Fatal("an account missing from the output must refuse the whole batch")
	}
}

func TestRemoteBatchOutputIgnoresUnknownAccountsAndBadLines(t *testing.T) {
	t.Parallel()
	dirs := map[string]string{"cc0": "/x"}
	out := "junk\nother\t1\tSET\t5\r\ncc0\t9\tSET\t-3\ncc0\t9\tBOGUS\ncc0\t10\tSET\t7\r\n"
	parsed, ok := ParseRemoteBatchOutput(out, dirs, nil)
	if !ok || len(parsed) != 1 || *parsed["cc0"].ExpiresAt != 7 || *parsed["cc0"].Mtime != "10" {
		t.Fatalf("got %+v %v", parsed, ok)
	}
}

func TestCollectLocalAccountsRereadsOnlyWhenTheMtimeMoves(t *testing.T) {
	t.Parallel()
	dirs := map[string]string{"cc0": "/a", "cc1": "/b"}
	mt := map[string]string{"/a": "1", "/b": "2"}
	reads := 0
	mtimeOf := func(d string) (string, bool) { v, ok := mt[d]; return v, ok }
	readOf := func(d string) (int64, bool) { reads++; return 42, true }

	first, changed := CollectLocalAccounts(dirs, nil, false, mtimeOf, readOf)
	if !changed || reads != 2 || *first["cc0"].ExpiresAt != 42 {
		t.Fatalf("first: changed=%v reads=%d %+v", changed, reads, first)
	}
	second, changed := CollectLocalAccounts(dirs, first, false, mtimeOf, readOf)
	if changed || reads != 2 || *second["cc1"].ExpiresAt != 42 {
		t.Fatalf("unchanged mtime must not reread: changed=%v reads=%d", changed, reads)
	}
	mt["/a"] = "9"
	_, changed = CollectLocalAccounts(dirs, second, false, mtimeOf, readOf)
	if !changed || reads != 3 {
		t.Fatalf("moved mtime must reread once: changed=%v reads=%d", changed, reads)
	}
	_, changed = CollectLocalAccounts(dirs, second, true, mtimeOf, readOf)
	if !changed || reads != 5 {
		t.Fatalf("force must reread every account: changed=%v reads=%d", changed, reads)
	}
	_, changed = CollectLocalAccounts(map[string]string{"cc0": "/a"}, second, false, mtimeOf, readOf)
	if !changed {
		t.Fatal("a dropped account is a change")
	}
}
