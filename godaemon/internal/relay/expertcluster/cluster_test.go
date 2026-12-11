package expertcluster

import (
	"math"
	"reflect"
	"testing"
)

func sp(s string) *string { return &s }

func ip(i int) *int { return &i }

func fp(f float64) *float64 { return &f }

func ids(cs []Cluster) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

func idOf(m *Member) string {
	if m == nil {
		return ""
	}
	return m.ID
}

func TestContextPctReadsTheAutoCompactIndependentRatioForClaude2_1_336(t *testing.T) {
	pct := func(body string) *float64 { s := `{"context_window":` + body + `}`; return contextPctOf(&s) }
	if p := pct(`{"used_percentage":57,"context_window_size":1000000,"total_input_tokens":284905}`); p == nil || math.Abs(*p-28.4905) >= 1e-6 {
		t.Fatal(p)
	}
	if p := pct(`{"used_percentage":70}`); p == nil || *p != 70 {
		t.Fatal(p)
	}
	if p := pct(`{"used_percentage":150}`); p != nil {
		t.Fatal("超出 0..=100 不排序")
	}
	if contextPctOf(nil) != nil {
		t.Fatal("nil")
	}
	bad := `{"context_window":{"used_percentage":70}} x`
	if contextPctOf(&bad) != nil {
		t.Fatal("trailing garbage must not parse")
	}
}

func m(id, model, effort, identity string) Member {
	x := Member{ID: id, Kind: "claude", Model: sp(model), ManagerUse: true, Running: true, Active: true}
	if effort != "" {
		x.Effort = sp(effort)
	}
	if identity != "" {
		x.Identity = sp(identity)
	}
	return x
}

func TestTierClassifiesModelFamiliesAndAutoSelectors(t *testing.T) {
	for _, c := range [][3]string{
		{"claude", "claude-haiku-5-5", "cheap"}, {"codex", "gpt-6-luna", "cheap"},
		{"agy", "gemini-3.8-flash-low", "cheap"}, {"agy", "gemini-3.8-flash-medium", "cheap"},
		{"claude", "sonnet-5-5", "standard"}, {"codex", "gpt-6-terra", "standard"},
		{"grok", "", "standard"}, {"agy", "", "standard"}, {"agy", "gemini-3.8-flash-high", "standard"},
		{"claude", "opus-5-5", "strong"}, {"claude", "fable-5-1", "strong"},
		{"codex", "gpt-6-sol", "strong"}, {"codex", "gpt-6-astra", "strong"}, {"other", "unknown", "standard"},
		{"claude", "Claude-HAIKU-5", "cheap"},
	} {
		var model *string
		if c[1] != "" {
			model = sp(c[1])
		}
		if got := TierOf(c[0], model); got != c[2] {
			t.Errorf("%s/%s: %s", c[0], c[1], got)
		}
	}
	if a, ok := ParseAutoTarget("auto:cheap:db"); !ok || !reflect.DeepEqual(a, AutoTarget{Tier: "cheap", Track: sp("db")}) {
		t.Fatal(a)
	}
	if a, ok := ParseAutoTarget("auto:strong"); !ok || !reflect.DeepEqual(a, AutoTarget{Tier: "strong"}) {
		t.Fatal(a)
	}
	for _, bad := range []string{"auto:unknown", "auto:cheap:", "auto:cheap:a:b", "auto:", "cheap", "haiku"} {
		if _, ok := ParseAutoTarget(bad); ok {
			t.Errorf("%q", bad)
		}
	}
}

func TestGroupsNeedTwoAndUseShortModelNames(t *testing.T) {
	cs := Group([]Member{m("a", "claude-haiku-4-5", "", ""), m("b", "claude-haiku-4-5", "", ""), m("c", "claude-sonnet-5-5", "", ""), m("d", "gpt-6.1-terra", "medium", ""), m("e", "gpt-6.1-terra", "medium", "")})
	if !reflect.DeepEqual(ids(cs), []string{"gpt-6.1-terra", "haiku"}) || len(cs[1].Members) != 2 {
		t.Fatal(ids(cs))
	}
}

func TestSameModelDifferentEffortOrIdentityGetsSuffixes(t *testing.T) {
	cs := Group([]Member{m("a", "claude-haiku-4-5", "low", ""), m("b", "claude-haiku-4-5", "low", ""), m("c", "claude-haiku-4-5", "high", ""), m("d", "claude-haiku-4-5", "high", "")})
	if !reflect.DeepEqual(ids(cs), []string{"haiku-high", "haiku-low"}) {
		t.Fatal(ids(cs))
	}
	cs = Group([]Member{m("a", "claude-haiku-4-5", "low", "x"), m("b", "claude-haiku-4-5", "low", "x"), m("c", "claude-haiku-4-5", "low", "y"), m("d", "claude-haiku-4-5", "low", "y")})
	if !reflect.DeepEqual(ids(cs), []string{"haiku-low-x", "haiku-low-y"}) {
		t.Fatal(ids(cs))
	}
}

func TestGeneratedNumberSuffixNeverCollidesWithNaturalName(t *testing.T) {
	cs := Group([]Member{m("a", "claude-haiku-4-5", "low", "cc1"), m("b", "claude-haiku-4-5", "low", "cc1"),
		m("c", "claude-haiku-5-5", "low", "cc1"), m("d", "claude-haiku-5-5", "low", "cc1"),
		m("e", "claude-haiku-5-5", "low", "cc1-2"), m("f", "claude-haiku-5-5", "low", "cc1-2")})
	names := ids(cs)
	uniq := map[string]bool{}
	for _, n := range names {
		uniq[n] = true
	}
	if len(uniq) != len(cs) {
		t.Fatalf("群集名必須唯一：%v", names)
	}
	if !reflect.DeepEqual(names, []string{"haiku-low-cc1", "haiku-low-cc1-2", "haiku-low-cc1-3"}) {
		t.Fatal(names)
	}
	for _, c := range cs {
		if c.Name == "haiku-low-cc1-2" && deref(c.Identity) != "cc1-2" {
			t.Fatal(deref(c.Identity))
		}
	}
}

func TestStoppedMembersStillCountAndStartOneAtATime(t *testing.T) {
	b := m("b", "claude-haiku-4-5", "", "")
	b.Running, b.Active = false, false
	a := m("a", "claude-haiku-4-5", "", "")
	a.Running, a.Active = false, false
	cs := Group([]Member{a, b})
	if len(cs) != 1 || cs[0].Name != "haiku" || len(cs[0].Members) != 2 {
		t.Fatal(ids(cs))
	}
	if idOf(cs[0].PickToStart()) != "a" {
		t.Fatal("a")
	}
	a.QuotaBlocked = true
	if idOf(PickToStartMember([]Member{a, b})) != "b" {
		t.Fatal("blocked stopped member is skipped")
	}
	b.QuotaBlocked = true
	if PickToStartMember([]Member{a, b}) != nil {
		t.Fatal("all blocked members are skipped")
	}
	a.Active, a.Starting = true, true
	if Group([]Member{a, b})[0].PickToStart() != nil {
		t.Fatal("已有啟動中的就不再啟動")
	}
}

func TestPickBestPrioritizesTrackThenContextThenCacheAndSkipsBlocked(t *testing.T) {
	a := m("a", "claude-haiku-4-5", "", "")
	a.Idle, a.Since = true, sp("2026-11-02T01:00:00Z")
	b := m("b", "claude-haiku-4-5", "", "")
	b.Idle, b.Since = true, sp("2026-11-02T02:00:00Z")
	c := m("c", "claude-haiku-4-5", "", "")
	c.Idle, c.Since, c.ManagerUse = true, sp("2026-11-02T03:00:00Z"), false
	a.ContextPct, a.Track = fp(90), sp("db")
	b.ContextPct = fp(20)
	c.ContextPct = fp(1)
	if idOf(PickBestMember([]Member{a, b, c}, sp("db"))) != "a" {
		t.Fatal("track priority beats context and cache")
	}
	a.QuotaBlocked = true
	z := b
	z.ID, z.Since, z.ContextPct = "z", sp("2026-11-02T03:00:00Z"), fp(20)
	members := []Member{a, b, z}
	if idOf(PickBestMember(members, nil)) != "z" {
		t.Fatal("equal context uses latest idle edge")
	}
	z2 := members[2]
	z2.ContextPct, z2.Since = fp(40), sp("2026-11-02T04:00:00Z")
	members = []Member{members[1], z2}
	if idOf(PickBestMember(members, nil)) != "b" {
		t.Fatal("lower context beats a warmer cache")
	}
	for i := range members {
		members[i].QuotaBlocked = true
	}
	if PickBestMember(members, nil) != nil {
		t.Fatal("all critical members behave as no idle candidates")
	}
	w := m("w", "claude-haiku-4-5", "", "")
	w.Working = true
	x := w
	x.ID = "x"
	if Group([]Member{w, x})[0].PickBest(nil) != nil {
		t.Fatal("working")
	}
}

func TestPickBestFollowsMenuOrderBeforeContextAndCache(t *testing.T) {
	mk := func(id string, pos *int, ctx float64, since string) Member {
		x := m(id, "claude-haiku-4-5", "", "")
		x.Idle, x.MenuPos, x.ContextPct, x.Since = true, pos, fp(ctx), sp(since)
		return x
	}
	top := mk("top", ip(0), 90, "2026-11-02T01:00:00Z")
	second := mk("second", ip(1), 10, "2026-11-02T05:00:00Z")
	if idOf(PickBestMember([]Member{second, top}, nil)) != "top" {
		t.Fatal("menu 上面的贏，即使 context 高、cache 冷")
	}
	tracked := second
	tracked.Track = sp("db")
	if idOf(PickBestMember([]Member{top, tracked}, sp("db"))) != "second" {
		t.Fatal("track 相符仍勝過 menu 位置")
	}
	unplaced := mk("unplaced", nil, 1, "2026-11-02T06:00:00Z")
	if idOf(PickBestMember([]Member{unplaced, second}, nil)) != "second" {
		t.Fatal("menu_pos=None 排在有位置的後面")
	}
	a := mk("a", nil, 30, "2026-11-02T01:00:00Z")
	b := mk("b", nil, 20, "2026-11-02T01:00:00Z")
	if idOf(PickBestMember([]Member{a, b}, nil)) != "b" {
		t.Fatal("menu 相同（都 None）退回 context")
	}
}

func TestPickToStartFollowsMenuOrderNotID(t *testing.T) {
	stopped := func(id string, pos *int) Member {
		x := m(id, "claude-haiku-4-5", "", "")
		x.Running, x.Active, x.MenuPos = false, false, pos
		return x
	}
	a := stopped("a", ip(1))
	b := stopped("b", ip(0))
	if idOf(PickToStartMember([]Member{a, b})) != "b" {
		t.Fatal("menu 上面的先啟動，不是 id 最小")
	}
	b.QuotaBlocked = true
	if idOf(PickToStartMember([]Member{a, b})) != "a" {
		t.Fatal("quota_blocked 照常跳過")
	}
	b.QuotaBlocked, b.MenuPos = false, nil
	if idOf(PickToStartMember([]Member{b, a})) != "a" {
		t.Fatal("沒位置的排最後")
	}
}

func TestShortModelSanitizeAndJSON(t *testing.T) {
	for _, c := range []struct {
		kind  string
		model *string
		want  string
	}{
		{"claude", nil, "claude"}, {"agy", sp("  "), "agy"}, {"codex", sp("GPT 6.1/Terra"), "gpt-6.1-terra"},
		{"claude", sp("claude-x"), "x"}, {"claude", sp("claude-"), "claude"}, {"claude", sp("Claude-Opus-5"), "opus"},
		{"codex", sp("gpt—測試"), "gpt"},
	} {
		if got := ShortModel(c.kind, c.model); got != c.want {
			t.Errorf("%s/%v: %q", c.kind, c.model, got)
		}
	}
	c := Cluster{Name: "haiku", Kind: "claude", Model: sp("claude-haiku-5-5"), Members: []Member{{ID: "a", Idle: true}, {ID: "b", Working: true}}}
	got := c.ToJSON()
	want := map[string]any{"name": "haiku", "kind": "claude", "model": "claude-haiku-5-5", "effort": nil, "identity": nil, "members": []any{"a", "b"}, "idle": 1, "working": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	k, err := KeyFromCluster("p", c).JSON()
	if err != nil || k != `{"project_id":"p","kind":"claude","model":"claude-haiku-5-5","effort":"","identity":""}` {
		t.Fatal(k, err)
	}
	if back, ok := ParseClusterKey(k); !ok || back.Model != "claude-haiku-5-5" {
		t.Fatal(back)
	}
	if _, ok := ParseClusterKey(`{"Project_ID":"p","kind":"claude","model":"m","effort":"","identity":""}`); ok {
		t.Fatal("key names are case-sensitive like serde")
	}
	if NamesByBot(Group([]Member{m("a", "claude-haiku-4-5", "", ""), m("b", "claude-haiku-4-5", "", "")}))["b"] != "haiku" {
		t.Fatal("names_by_bot")
	}
}

func TestPickBestTieBreakersMatchRust(t *testing.T) {
	mk := func(id string, ctx *float64) Member {
		x := m(id, "claude-haiku-4-5", "", "")
		x.Idle, x.ContextPct, x.Since = true, ctx, sp("2026-11-02T01:00:00Z")
		return x
	}
	if idOf(PickBestMember([]Member{mk("a", fp(0.0)), mk("b", fp(math.Copysign(0, -1)))}, nil)) != "b" {
		t.Fatal("context 比較照 f64::total_cmp：-0.0 小於 0.0")
	}
	if idOf(PickBestMember([]Member{mk("b", fp(20)), mk("a", fp(20))}, nil)) != "a" {
		t.Fatal("完全平手依 id 由小到大")
	}
	stopped := mk("a", fp(1))
	stopped.Running = false
	if idOf(PickBestMember([]Member{stopped, mk("b", fp(90))}, nil)) != "b" {
		t.Fatal("Idle 但沒在跑的成員不能挑")
	}
	if idOf(PickBestMember([]Member{mk("a", nil), mk("b", fp(25))}, nil)) != "b" {
		t.Fatal("未知 context 當 50，輸給 25%")
	}
	if idOf(PickBestMember([]Member{mk("b", fp(75)), mk("a", nil)}, nil)) != "a" {
		t.Fatal("未知 context 當 50，勝過 75%")
	}
}
