package main

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

type request struct {
	label     string
	path      string
	query     string
	principal principal
	real      bool
	forwarded bool
}

type route struct {
	batch            string
	pattern          string
	list             string
	forwardsStranger bool
	forwardsBadText  bool
	build            func(r route, p *pool) []request
}

var plan = []route{
	{batch: "1A", pattern: "/api/capabilities", list: "capabilities", build: fixed()},
	{batch: "1A", pattern: "/api/model-mode", build: fixed()},
	{batch: "1A", pattern: "/api/identity-prefs", list: "disabled", build: fixed()},
	{batch: "1A", pattern: "/api/kind-prefs", list: "disabled", build: fixed()},
	{batch: "1A", pattern: "/api/drafts", list: "drafts", build: fixed()},
	{batch: "1A", pattern: "/api/intents", list: "intents", build: fixed()},
	{batch: "1A", pattern: "/api/panes", list: "panes", build: fixed(
		"unowned=1", "unowned=true", "unowned=0", "unowned=", "unowned=yes",
		"unowned=1&unowned=0", "unowned=0&unowned=1", "unowned=%31", "%75nowned=1")},
	{batch: "1A", pattern: "/api/release-triage", list: "rows", build: releaseTriage},
	{batch: "1A", pattern: "/api/translate-records", list: "records", build: translateRecords},
	{batch: "1A", pattern: "/api/messages/{id}/translate-record", list: "record", build: translateRecord},
	{batch: "1A", pattern: "/api/bots/update-restart", list: "bot_ids", build: fixed()},
	{batch: "1A", pattern: "/api/schedules/{id}", build: schedule},
	{batch: "1A", pattern: "/api/schedules/{id}/history", list: "occurrences", build: scheduleHistory},
	{batch: "1A", pattern: "/api/projects/{id}/schedules", list: "schedules",
		build: perProject(func(s projectSample) bool { return len(s.schedules) > 0 })},
	{batch: "1A", pattern: "/api/projects/{id}/panes", list: "panes",
		build: perProject(func(s projectSample) bool { return s.panes > 0 })},
	{batch: "1A", pattern: "/api/projects/{id}/deleted-bots", list: "bots",
		build: perProject(func(s projectSample) bool { return len(s.deletedBots) > 0 })},
	{batch: "1A", pattern: "/api/projects/{id}/lineage", list: "sessions", forwardsBadText: true, build: lineage},
	{batch: "1A", pattern: "/api/projects/{id}/lineage/stats", list: "lines", forwardsBadText: true, build: perProject(hasLines)},
	{batch: "1B", pattern: "/api/supervisor/approvals", list: "approvals", forwardsStranger: true, build: approvals},
	{batch: "1B", pattern: "/api/supervisor/leases", list: "leases", forwardsStranger: true, build: fixed()},
	{batch: "1B", pattern: "/api/supervisor/incidents", list: "incidents", forwardsStranger: true, build: incidents},
	{batch: "1B", pattern: "/api/supervisor/evidence", list: "messages", forwardsStranger: true, build: evidence},
	{batch: "1B", pattern: "/api/supervisor/assignments", list: "assignments", forwardsStranger: true, build: assignments},
	{batch: "1B", pattern: "/api/supervisor/assignments/{id}", forwardsStranger: true, build: assignment},
	{batch: "1C", pattern: "/api/bots/{id}/messages", list: "messages", forwardsStranger: true, build: messages},
}

func selectRoutes(list string) ([]route, error) {
	if list == "" {
		return plan, nil
	}
	want := map[string]bool{}
	for i, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		found := false
		for _, r := range plan {
			if r.pattern == name || r.batch == name {
				want[r.pattern], found = true, true
			}
		}
		if !found {
			return nil, fmt.Errorf("entry %d is not one of the 25 routes or a batch (1A, 1B, 1C)", i+1)
		}
	}
	out := slices.DeleteFunc(slices.Clone(plan), func(r route) bool { return !want[r.pattern] })
	if len(out) == 0 {
		return nil, errors.New("selected nothing")
	}
	return out, nil
}

type builder struct {
	route route
	out   []request
}

func (b *builder) path(id string) string {
	return strings.Replace(b.route.pattern, "{id}", id, 1)
}

func (b *builder) real(id, label, rawQuery string) {
	b.out = append(b.out, request{label: label, path: b.path(url.PathEscape(id)), query: rawQuery, real: true})
}

func (b *builder) edge(id, label, rawQuery string) {
	b.out = append(b.out, request{label: label, path: b.path(url.PathEscape(id)), query: rawQuery})
}

func (b *builder) edges(id, prefix string, queries ...string) {
	for _, q := range queries {
		label := q
		if len(label) > 60 {
			label = fmt.Sprintf("%s...(%d chars)", label[:20], len(label))
		}
		b.edge(id, strings.TrimSpace(prefix+" "+label), q)
	}
}

func (b *builder) strangers(id string) {
	path := b.path(url.PathEscape(id))
	b.out = append(b.out,
		request{label: "no credential", path: path, principal: asNobody, forwarded: b.route.forwardsStranger},
		request{label: "wrong credential", path: path, principal: asWrongToken, forwarded: b.route.forwardsStranger})
}

func (b *builder) badIDs(id string) {
	b.edge(unknownID, "unknown id", "")
	for _, raw := range []string{"no%2Fsuch", "%FF", "%20"} {
		b.out = append(b.out, request{label: "id " + raw, path: b.path(raw), forwarded: b.route.forwardsBadText && raw == "%FF"})
	}
	if id != "" {
		b.out = append(b.out, request{label: "percent-encoded id", path: b.path(fmt.Sprintf("%%%02X", id[0]) + url.PathEscape(id[1:]))})
	}
}

func (b *builder) finish(id string) []request {
	b.edges(id, "", "cutover_diff_unknown=1")
	b.strangers(id)
	return b.out
}

func integerEdges(name string) []string {
	var out []string
	for _, v := range []string{"0", "-1", "1", "1000000", "99999999999999999999", "abc", "", "1.5", "%2B1", "%31"} {
		out = append(out, name+"="+v)
	}
	return append(out, name+"=1&"+name+"=2", "%"+fmt.Sprintf("%02X", name[0])+name[1:]+"=1")
}

func textEdges(name string) []string {
	return []string{name + "=", name + "=" + unknownID, name + "=%FF", name + "=%", name + "=x;y", name + "=x&" + name + "=" + unknownID}
}

func fixed(queries ...string) func(route, *pool) []request {
	return func(r route, _ *pool) []request {
		b := &builder{route: r}
		b.real("", "plain", "")
		b.edges("", "", queries...)
		return b.finish("")
	}
}

func hasLines(s projectSample) bool { return len(s.lines) > 0 }

func perProject(rich func(projectSample) bool) func(route, *pool) []request {
	return func(r route, p *pool) []request {
		b := &builder{route: r}
		first := ""
		for i, s := range p.projectsBy(rich) {
			if i == 0 {
				first = s.id
			}
			b.real(s.id, fmt.Sprintf("project#%d", i+1), "")
		}
		b.badIDs(first)
		return b.finish(orUnknown(first))
	}
}

func orUnknown(id string) string {
	if id == "" {
		return unknownID
	}
	return id
}

func releaseTriage(r route, p *pool) []request {
	b := &builder{route: r}
	b.real("", "plain", "")
	for i, s := range p.triage() {
		b.real("", fmt.Sprintf("kind,version=row#%d", i+1), query("kind", s.kind, "version", s.version))
		if i == 0 {
			b.edge("", "kind=row#1", query("kind", s.kind))
			b.edge("", "version=v+row#1", query("version", "v"+s.version))
			b.edge("", "version=text+row#1", query("version", "release "+s.version))
		}
	}
	b.edges("", "", textEdges("kind")...)
	b.edges("", "", textEdges("version")...)
	return b.finish("")
}

func translateRecords(r route, p *pool) []request {
	b := &builder{route: r}
	_, projects, next := p.translations()
	b.real("", "plain", "")
	b.real("", "limit=200", "limit=200")
	if next != "" {
		b.real("", "before=<next_before>", query("before", next))
		b.edge("", "limit=1&before=<next_before>", query("limit", "1", "before", next))
	}
	for i, id := range spread(projects, p.limit) {
		b.real("", fmt.Sprintf("project_id=project#%d", i+1), query("project_id", id))
	}
	for _, q := range integerEdges("limit") {
		b.edges("", "", q)
		value := strings.TrimPrefix(q, "limit=")
		if slices.Contains([]string{"-1", "99999999999999999999", "abc", "", "1.5", "%2B1"}, value) {
			b.out[len(b.out)-1].forwarded = true
		}
	}
	b.edges("", "", "filter=retried", "filter=failed", "filter=rejected", "filter=", "filter=nope", "filter=failed&filter=retried")
	b.edges("", "", textEdges("project_id")...)
	b.edges("", "", textEdges("before")...)
	return b.finish("")
}

func translateRecord(r route, p *pool) []request {
	b := &builder{route: r}
	translated, _, _ := p.translations()
	var plain []string
	for _, s := range p.talkingBots() {
		plain = append(plain, s.messages...)
	}
	plain = slices.DeleteFunc(plain, func(id string) bool { return slices.Contains(translated, id) })
	first := ""
	for i, id := range append(spread(translated, p.limit), spread(plain, p.limit)...) {
		if i == 0 {
			first = id
		}
		b.real(id, fmt.Sprintf("message#%d", i+1), "")
	}
	b.badIDs(first)
	return b.finish(orUnknown(first))
}

func schedule(r route, p *pool) []request {
	b := &builder{route: r}
	first := ""
	for i, s := range p.schedules() {
		if i == 0 {
			first = s.id
		}
		b.real(s.id, fmt.Sprintf("schedule#%d", i+1), "")
		if s.code != "" {
			b.real(s.code, fmt.Sprintf("schedule#%d by code", i+1), "")
			b.edge(strings.ToLower(s.code), fmt.Sprintf("schedule#%d by lower-case code", i+1), "")
		}
	}
	for _, code := range []string{"S0", "S999999999", "S9999999999"} {
		b.edge(code, "code "+code, "")
	}
	b.badIDs(first)
	return b.finish(orUnknown(first))
}

func scheduleHistory(r route, p *pool) []request {
	b := &builder{route: r}
	first := ""
	for i, s := range p.schedules() {
		if i == 0 {
			first = s.id
		}
		b.real(s.id, fmt.Sprintf("schedule#%d", i+1), "")
		b.real(s.id, fmt.Sprintf("schedule#%d page 2", i+1), "limit=1&offset=1")
		if i == 0 && s.code != "" {
			b.real(s.code, "schedule#1 by code", "limit=100")
		}
	}
	id := orUnknown(first)
	b.edges(id, "", integerEdges("limit")...)
	b.edges(id, "", "limit=100", "limit=101")
	b.edges(id, "", integerEdges("offset")...)
	b.edges(unknownID, "unknown id", "limit=abc", "limit=0")
	b.badIDs(first)
	return b.finish(id)
}

func lineage(r route, p *pool) []request {
	b := &builder{route: r}
	first, line := "", ""
	for i, s := range p.projectsBy(hasLines) {
		if i == 0 {
			first = s.id
		}
		b.real(s.id, fmt.Sprintf("project#%d", i+1), "")
		for j, name := range spread(s.lines, p.limit) {
			if line == "" {
				line = name
			}
			b.real(s.id, fmt.Sprintf("project#%d line=line#%d", i+1, j+1), query("line", name))
		}
	}
	id := orUnknown(first)
	if line != "" {
		b.edge(id, "line=<spaces>line#1", query("line", "  "+line+" "))
		b.edge(id, "line=line#1&state=checkpoint", query("line", line, "state", "checkpoint"))
	}
	b.edges(id, "", "state=checkpoint", "state=active", "state=retired", "state=+active+", "state=ACTIVE", "line=+", "line=-x",
		"line="+strings.Repeat("a", 64), "line="+strings.Repeat("a", 65))
	for _, name := range []string{"line", "state"} {
		for _, q := range textEdges(name) {
			b.edges(id, "", q)
			b.out[len(b.out)-1].forwarded = strings.ContainsAny(q, "%;&")
		}
	}
	b.badIDs(first)
	return b.finish(id)
}

func approvals(r route, p *pool) []request {
	b := &builder{route: r}
	b.real("", "plain", "")
	for i, id := range p.approvals() {
		b.real("", fmt.Sprintf("id=approval#%d", i+1), query("id", id))
		if i == 0 {
			b.edge("", "id=<spaces>approval#1", query("id", " "+id+" "))
		}
	}
	b.edges("", "", "id=+")
	b.edges("", "", textEdges("id")...)
	return b.finish("")
}

func incidents(r route, _ *pool) []request {
	b := &builder{route: r}
	b.real("", "plain", "")
	b.real("", "all=1", "all=1")
	b.real("", "all=1&limit=1000", "all=1&limit=1000")
	b.edges("", "", "all=true", "all=yes", "all=0", "all=", "all=TRUE", "all=1&all=0", "%61ll=%31")
	for _, q := range integerEdges("limit") {
		b.edges("", "", "all=1&"+q)
	}
	b.edges("", "", "limit=abc")
	return b.finish("")
}

func cursorEdges(prefix string) []string {
	var out []string
	for _, raw := range []string{"", "x", "[]", `["a"]`, `["a","b","c"]`, `["a",null]`, `[null,null]`, "null", `["a",1]`, `["","" ]`,
		`["a","b"] x`, `["` + strings.Repeat("a", 506) + `",""]`, `["` + strings.Repeat("a", 507) + `",""]`} {
		out = append(out, prefix+query("before", raw))
	}
	return append(out, prefix+"before=%FF", prefix+"before=%", prefix+query("before", "[]", "before", `["9","9"]`))
}

func evidence(r route, p *pool) []request {
	b := &builder{route: r}
	term, next := p.evidenceCursor()
	found := query("q", term)
	b.real("", "q=<term>", found)
	b.real("", "q=<term>&limit=100", found+"&limit=100")
	if next != "" {
		b.real("", "q=<term>&before=<next_cursor>", found+"&"+query("before", next))
	}
	for i, s := range p.talkingBots() {
		b.real("", fmt.Sprintf("q=<term>&bot_id=bot#%d", i+1), found+"&"+query("bot_id", s.id))
	}
	for i, s := range spread(p.allProjects(), p.limit) {
		b.real("", fmt.Sprintf("q=<term>&project_id=project#%d", i+1), found+"&"+query("project_id", s.id))
	}
	b.edges("", "", "", "q=", "q=+", "q=%25", "q=_", "q=%5C", "q=100%", "q=%FF", "q=x;y", "q=e&q=a", "%71=e",
		"q="+strings.Repeat("e", 500), "q="+strings.Repeat("e", 501))
	b.edges("", "", "q=e&bot_id=", "q=e&bot_id="+unknownID, "q=e&bot_id=x&bot_id="+unknownID, "q=e&project_id=", "q=e&project_id="+unknownID)
	for _, q := range integerEdges("limit") {
		b.edges("", "", "q=e&"+q)
	}
	b.edges("", "", cursorEdges("q=e&")...)
	b.edges("", "", "limit=abc", "limit=abc&before=x&q=")
	return b.finish("")
}

func assignments(r route, p *pool) []request {
	b := &builder{route: r}
	_, next := p.assignments()
	b.real("", "plain", "")
	b.real("", "limit=500", "limit=500")
	b.real("", "status=open", "status=open")
	if next != "" {
		b.real("", "before=<next_cursor>", query("before", next))
		b.edge("", "limit=1&before=<next_cursor>", query("limit", "1", "before", next))
	}
	b.edges("", "", "status=awaiting_review", "status=blocked", "status=+open+", "status=+", "status=OPEN", "status=open&status=blocked")
	b.edges("", "", textEdges("status")...)
	b.edges("", "", integerEdges("limit")...)
	b.edges("", "", cursorEdges("")...)
	b.edges("", "", "limit=abc&before=x")
	return b.finish("")
}

func assignment(r route, p *pool) []request {
	b := &builder{route: r}
	ids, _ := p.assignments()
	first := ""
	for i, id := range ids {
		if i == 0 {
			first = id
		}
		b.real(id, fmt.Sprintf("assignment#%d", i+1), "")
	}
	b.badIDs(first)
	return b.finish(orUnknown(first))
}

func messages(r route, p *pool) []request {
	b := &builder{route: r}
	bots := p.talkingBots()
	for i, s := range bots {
		who := fmt.Sprintf("bot#%d", i+1)
		b.real(s.id, who, "")
		b.real(s.id, who+" limit=500", "limit=500")
		b.real(s.id, who+" before=<middle message>", query("limit", "2", "before", s.messages[len(s.messages)/2]))
		if s.turn != "" {
			b.real(s.id, who+" turn_id=<turn>", query("turn_id", s.turn))
		}
		b.real(s.id, who+" role=assistant", "role=assistant")
	}
	if len(bots) > 0 {
		first := bots[0]
		b.edge(first.id, "before=<oldest message>", query("before", first.messages[0]))
		if len(bots) > 1 {
			b.edge(first.id, "before=<message of bot#2>", query("before", bots[1].messages[0]))
			b.edge(first.id, "before twice", query("before", bots[1].messages[0], "before", first.messages[len(first.messages)-1]))
		}
		b.edges(first.id, "", "role=user", "role=system", "role=USER")
		b.edges(first.id, "", textEdges("role")...)
		b.edges(first.id, "", textEdges("turn_id")...)
		b.edges(first.id, "", textEdges("before")...)
		b.edges(first.id, "", integerEdges("limit")...)
		b.edges(first.id, "", "limit=501", "role=nope&before="+unknownID)
		b.badIDs(first.id)
		return b.finish(first.id)
	}
	b.badIDs("")
	return b.finish(unknownID)
}
