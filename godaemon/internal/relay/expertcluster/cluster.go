package expertcluster

import (
	"cmp"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Member struct {
	ID           string
	Name         string
	QuotaKey     string
	Kind         string
	Model        *string
	Effort       *string
	Identity     *string
	Track        *string
	ManagerUse   bool
	Running      bool
	Active       bool
	Starting     bool
	Idle         bool
	Working      bool
	Queue        int
	Since        *string
	QuotaBlocked bool
	First        bool
	BlockDrop    string
	RunModel     *string
	ContextPct   *float64
	MenuPos      *int
}

func (m Member) OffTier() bool { return TierOf(m.Kind, m.PickModel()) != TierOf(m.Kind, m.Model) }

func (m Member) PickModel() *string {
	if m.RunModel != nil {
		return m.RunModel
	}
	return m.Model
}

type Cluster struct {
	Name     string
	Kind     string
	Model    *string
	Effort   *string
	Identity *string
	Members  []Member
}

type ClusterKey struct {
	ProjectID string `json:"project_id"`
	Kind      string `json:"kind"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	Identity  string `json:"identity"`
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func KeyFromCluster(projectID string, c Cluster) ClusterKey {
	return ClusterKey{ProjectID: projectID, Kind: c.Kind, Model: deref(c.Model), Effort: deref(c.Effort), Identity: deref(c.Identity)}
}

func (k ClusterKey) matches(m Member) bool {
	return k.Kind == m.Kind && k.Model == deref(m.Model) && k.Effort == deref(m.Effort) && k.Identity == deref(m.Identity)
}

func (k ClusterKey) JSON() (string, error) { return serdejson.MarshalString(k) }

func ParseClusterKey(raw string) (ClusterKey, bool) {
	var k ClusterKey
	if err := serdejson.UnmarshalString(raw, &k); err != nil {
		return ClusterKey{}, false
	}
	return k, true
}

func (c Cluster) IdleCount() int {
	n := 0
	for _, m := range c.Members {
		if m.Idle {
			n++
		}
	}
	return n
}

func (c Cluster) WorkingCount() int {
	n := 0
	for _, m := range c.Members {
		if m.Working {
			n++
		}
	}
	return n
}

func (c Cluster) ToJSON() map[string]any {
	ids := make([]any, len(c.Members))
	for i, m := range c.Members {
		ids[i] = m.ID
	}
	opt := func(s *string) any {
		if s == nil {
			return nil
		}
		return *s
	}
	return map[string]any{"name": c.Name, "kind": c.Kind, "model": opt(c.Model), "effort": opt(c.Effort), "identity": opt(c.Identity),
		"members": ids, "idle": c.IdleCount(), "working": c.WorkingCount()}
}

func (c Cluster) PickBest(wantTrack *string) *Member { return PickBestMember(c.Members, wantTrack) }

func (c Cluster) PickToStart() *Member { return PickToStartMember(c.Members) }

func (c Cluster) Restricted(s Scope) Cluster {
	out := c
	out.Members = nil
	for _, m := range c.Members {
		if s.Allows(m.ID) {
			out.Members = append(out.Members, m)
		}
	}
	return out
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpMenu(a, b Member) int {
	an, bn := a.MenuPos == nil, b.MenuPos == nil
	if an != bn {
		if an {
			return 1
		}
		return -1
	}
	if an {
		return 0
	}
	return cmpInt(*a.MenuPos, *b.MenuPos)
}

func cmpOptStr(a, b *string) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	return strings.Compare(*a, *b)
}

func ctxOr50(m Member) float64 {
	if m.ContextPct == nil {
		return 50
	}
	return *m.ContextPct
}

func totalOrderKey(f float64) int64 {
	i := int64(math.Float64bits(f))
	return i ^ int64(uint64(i>>63)>>1)
}

func cmpFloat(a, b float64) int {
	ka, kb := totalOrderKey(a), totalOrderKey(b)
	switch {
	case ka < kb:
		return -1
	case ka > kb:
		return 1
	}
	return 0
}

func (m Member) OnTrack(wantTrack *string) bool {
	return wantTrack != nil && m.Track != nil && *m.Track == *wantTrack
}

func cmpTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

func pickBestCmp(a, b Member, wantTrack *string) int {
	if c := cmpTrue(a.OnTrack(wantTrack), b.OnTrack(wantTrack)); c != 0 {
		return c
	}
	if c := cmpMenu(a, b); c != 0 {
		return c
	}
	if c := cmpFloat(ctxOr50(a), ctxOr50(b)); c != 0 {
		return c
	}
	if c := cmpOptStr(b.Since, a.Since); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

func CompareMembers(a, b Member, wantTrack *string) int { return pickBestCmp(a, b, wantTrack) }

func minBy(members []Member, keep func(Member) bool, cmp func(a, b Member) int) *Member {
	var best *Member
	for i := range members {
		m := &members[i]
		if !keep(*m) {
			continue
		}
		if best == nil || cmp(*m, *best) < 0 {
			best = m
		}
	}
	return best
}

func pickable(m Member) bool { return m.ManagerUse && m.Running && m.Idle && !m.QuotaBlocked }

func PickBestMember(members []Member, wantTrack *string) *Member {
	return minBy(members, pickable, func(a, b Member) int { return pickBestCmp(a, b, wantTrack) })
}

func PickAutoMember(members []Member, wantTrack *string) *Member {
	return minBy(members, pickable, func(a, b Member) int {
		return cmp.Or(cmpTrue(a.OnTrack(wantTrack), b.OnTrack(wantTrack)), cmpTrue(a.First, b.First), pickBestCmp(a, b, wantTrack))
	})
}

func PickToStartMember(members []Member) *Member {
	for _, m := range members {
		if m.Starting {
			return nil
		}
	}
	return minBy(members, func(m Member) bool { return m.ManagerUse && !m.Active && !m.QuotaBlocked }, func(a, b Member) int {
		if c := cmpMenu(a, b); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func TierOf(_ string, model *string) string {
	m := asciiLower(deref(model))
	switch {
	case strings.Contains(m, "haiku") || strings.Contains(m, "luna") ||
		(strings.Contains(m, "gemini") && (strings.Contains(m, "flash-low") || strings.Contains(m, "flash-medium"))):
		return "cheap"
	case strings.Contains(m, "opus") || strings.Contains(m, "fable") || strings.Contains(m, "sol") || strings.Contains(m, "astra"):
		return "strong"
	}
	return "standard"
}

type AutoTarget struct {
	Tier  string
	Track *string
}

func ParseAutoTarget(selector string) (AutoTarget, bool) {
	rest, ok := strings.CutPrefix(selector, "auto:")
	if !ok {
		return AutoTarget{}, false
	}
	parts := strings.SplitN(rest, ":", 3)
	switch parts[0] {
	case "cheap", "standard", "strong":
	default:
		return AutoTarget{}, false
	}
	if len(parts) == 3 {
		return AutoTarget{}, false
	}
	t := AutoTarget{Tier: parts[0]}
	if len(parts) == 2 {
		if parts[1] == "" {
			return AutoTarget{}, false
		}
		track := parts[1]
		t.Track = &track
	}
	return t, true
}

func contextPctOf(statusJSON *string) *float64 {
	if statusJSON == nil {
		return nil
	}
	v, err := serdejson.DecodeAny(*statusJSON)
	if err != nil {
		return nil
	}
	status, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	pct, ok := keepwarm.ClaudeContextPct(status, promptcache.ClaudePctIsLegacy(status))
	if !ok || math.IsInf(pct, 0) || math.IsNaN(pct) || pct < 0 || pct > 100 {
		return nil
	}
	return &pct
}

func memberOf(bot db.Bot, run *db.Run) Member {
	running := run != nil && run.State == "running"
	m := Member{ID: bot.ID, Name: bot.Name, Kind: bot.Kind, Model: bot.Model, Effort: bot.Effort, Identity: bot.Identity, Track: bot.Track,
		ManagerUse: bot.ManagerUse == 1, Running: running, Active: run != nil, Starting: run != nil && run.State == "starting",
		Idle: running && run.AgentStatus == "idle", Working: running && run.AgentStatus == "working"}
	if run != nil {
		m.Since = run.AgentStatusSince
		m.ContextPct = contextPctOf(run.StatusJSON)
	}
	return m
}

func isExecutorBot(b db.Bot, projectID string) bool {
	return b.ProjectID == projectID && b.Role != nil && *b.Role == "executor" && b.ParentBotID == nil && b.DeletedAt == nil && !kinds.IsAPI(b.Kind)
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func isASCIIAlnum(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func sanitize(s string) string {
	var out strings.Builder
	last := rune(0)
	for _, c := range asciiLower(s) {
		if !(isASCIIAlnum(c) || c == '.' || c == '-') {
			c = '-'
		}
		if c == '-' && last == '-' {
			continue
		}
		out.WriteRune(c)
		last = c
	}
	return strings.Trim(out.String(), "-")
}

func ShortModel(kind string, model *string) string {
	if model == nil || strings.TrimSpace(*model) == "" {
		return sanitize(kind)
	}
	low := asciiLower(strings.TrimSpace(*model))
	for _, fam := range []string{"haiku", "sonnet", "opus", "fable"} {
		if strings.Contains(low, fam) {
			return fam
		}
	}
	s := sanitize(strings.TrimPrefix(low, "claude-"))
	if s == "" {
		return sanitize(kind)
	}
	return s
}

type groupKey [4]string

func Group(members []Member) []Cluster {
	by := map[groupKey][]Member{}
	var keys []groupKey
	for _, m := range members {
		k := groupKey{m.Kind, deref(m.Model), deref(m.Effort), deref(m.Identity)}
		if _, ok := by[k]; !ok {
			keys = append(keys, k)
		}
		by[k] = append(by[k], m)
	}
	sort.Slice(keys, func(i, j int) bool {
		for x := 0; x < 4; x++ {
			if keys[i][x] != keys[j][x] {
				return keys[i][x] < keys[j][x]
			}
		}
		return false
	})
	var groups []Cluster
	var names []string
	for _, k := range keys {
		v := by[k]
		if len(v) < 2 {
			continue
		}
		v = append([]Member(nil), v...)
		sort.SliceStable(v, func(i, j int) bool { return v[i].ID < v[j].ID })
		names = append(names, ShortModel(k[0], v[0].Model))
		groups = append(groups, Cluster{Kind: k[0], Model: v[0].Model, Effort: v[0].Effort, Identity: v[0].Identity, Members: v})
	}
	collides := func(ns []string, i int) bool {
		for j, n := range ns {
			if j != i && n == ns[i] {
				return true
			}
		}
		return false
	}
	for step := 0; step < 2; step++ {
		snapshot := append([]string(nil), names...)
		for i := range names {
			if !collides(snapshot, i) {
				continue
			}
			part := groups[i].Effort
			if step == 1 {
				part = groups[i].Identity
			}
			if part != nil {
				if p := sanitize(*part); p != "" {
					names[i] = names[i] + "-" + p
				}
			}
		}
	}
	snapshot := append([]string(nil), names...)
	used := map[string]bool{}
	for _, n := range snapshot {
		used[n] = true
	}
	seen := map[string]bool{}
	for i := range names {
		if !collides(snapshot, i) {
			continue
		}
		if !seen[snapshot[i]] {
			seen[snapshot[i]] = true
			continue
		}
		n := 2
		for used[snapshot[i]+"-"+strconv.Itoa(n)] {
			n++
		}
		names[i] = snapshot[i] + "-" + strconv.Itoa(n)
		used[names[i]] = true
	}
	for i := range groups {
		groups[i].Name = names[i]
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	return groups
}

func ClustersOf(bots []db.Bot, runs map[string]db.Run, projectID string) []Cluster {
	var members []Member
	for _, b := range bots {
		if !isExecutorBot(b, projectID) {
			continue
		}
		var run *db.Run
		if r, ok := runs[b.ID]; ok {
			run = &r
		}
		members = append(members, memberOf(b, run))
	}
	return Group(members)
}

func NamesByBot(clusters []Cluster) map[string]string {
	out := map[string]string{}
	for _, c := range clusters {
		for _, m := range c.Members {
			out[m.ID] = c.Name
		}
	}
	return out
}

type Scope struct {
	all bool
	ids map[string]struct{}
}

func ScopeAll() Scope { return Scope{all: true} }

func ScopeSpecialist(ids map[string]struct{}) Scope {
	if ids == nil {
		ids = map[string]struct{}{}
	}
	return Scope{ids: ids}
}

func (s Scope) IsAll() bool { return s.all }

func (s Scope) IDs() map[string]struct{} { return s.ids }

func (s Scope) Allows(botID string) bool {
	if s.all {
		return true
	}
	_, ok := s.ids[botID]
	return ok
}
