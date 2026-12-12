package main

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
)

const (
	discoveryProjects = 40
	probesPerSample   = 4
	unknownID         = "cutover-diff-no-such-id"
)

var searchTerms = []string{"e", "a", "的"}

type botSample struct {
	id       string
	messages []string
	turn     string
}

type scheduleSample struct {
	id   string
	code string
}

type projectSample struct {
	id          string
	schedules   []scheduleSample
	deletedBots []string
	lines       []string
	panes       int
}

type triageSample struct {
	kind    string
	version string
}

type pool struct {
	ctx      context.Context
	rust     *client
	names    *namer
	limit    int
	problems []string

	stateRead    bool
	projectIDs   []string
	botIDs       []string
	projectsRead bool
	projects     []projectSample
	botsRead     bool
	bots         []botSample
}

func query(pairs ...string) string {
	out := ""
	for i := 0; i+1 < len(pairs); i += 2 {
		if out != "" {
			out += "&"
		}
		out += pairs[i] + "=" + url.QueryEscape(pairs[i+1])
	}
	return out
}

func (p *pool) read(what, path, rawQuery string, into any) bool {
	res, problem := p.rust.get(p.ctx, asUser, path, rawQuery)
	switch {
	case problem != "":
	case res.status != 200:
		problem = "unexpected_status"
	case json.Unmarshal(res.body, into) != nil:
		problem = "unexpected_body"
	default:
		return true
	}
	if entry := what + ": " + problem; !slices.Contains(p.problems, entry) {
		p.problems = append(p.problems, entry)
	}
	return false
}

func spread[T any](list []T, n int) []T {
	if len(list) <= n {
		return list
	}
	out := make([]T, 0, n)
	for i := range n {
		out = append(out, list[i*len(list)/n])
	}
	return out
}

func (p *pool) readState() {
	if p.stateRead {
		return
	}
	p.stateRead = true
	var state struct {
		Projects []struct {
			ID   string `json:"id"`
			Bots []struct {
				ID string `json:"id"`
			} `json:"bots"`
		} `json:"projects"`
	}
	if !p.read("state", "/api/state", "", &state) {
		return
	}
	for _, project := range state.Projects {
		p.projectIDs = append(p.projectIDs, project.ID)
		for _, bot := range project.Bots {
			p.botIDs = append(p.botIDs, bot.ID)
		}
	}
	p.names.hide(p.projectIDs...)
	p.names.hide(p.botIDs...)
}

func (p *pool) allProjects() []projectSample {
	if p.projectsRead {
		return p.projects
	}
	p.projectsRead = true
	p.readState()
	for _, id := range spread(p.projectIDs, discoveryProjects) {
		s := projectSample{id: id}
		at := "/api/projects/" + url.PathEscape(id)
		var schedules struct {
			Schedules []struct {
				ID   string `json:"id"`
				Code string `json:"code"`
			} `json:"schedules"`
		}
		p.read("project schedules", at+"/schedules", "", &schedules)
		for _, v := range schedules.Schedules {
			s.schedules = append(s.schedules, scheduleSample{v.ID, v.Code})
			p.names.hide(v.ID, v.Code)
		}
		var deleted struct {
			Bots []struct {
				ID string `json:"id"`
			} `json:"bots"`
		}
		p.read("deleted bots", at+"/deleted-bots", "", &deleted)
		for _, v := range deleted.Bots {
			s.deletedBots = append(s.deletedBots, v.ID)
			p.names.hide(v.ID)
		}
		var lineage struct {
			Sessions []struct {
				Line string `json:"line"`
			} `json:"sessions"`
		}
		p.read("lineage", at+"/lineage", "", &lineage)
		for _, v := range lineage.Sessions {
			if !slices.Contains(s.lines, v.Line) {
				s.lines = append(s.lines, v.Line)
				p.names.hide(v.Line)
			}
		}
		var panes struct {
			Panes []json.RawMessage `json:"panes"`
		}
		p.read("project panes", at+"/panes", "", &panes)
		s.panes = len(panes.Panes)
		p.projects = append(p.projects, s)
	}
	return p.projects
}

func (p *pool) projectsBy(rich func(projectSample) bool) []projectSample {
	var with, without []projectSample
	for _, s := range p.allProjects() {
		if rich(s) {
			with = append(with, s)
		} else {
			without = append(without, s)
		}
	}
	picked := spread(with, p.limit)
	return append(slices.Clone(picked), spread(without, p.limit-len(picked))...)
}

func (p *pool) schedules() []scheduleSample {
	var all []scheduleSample
	for _, s := range p.allProjects() {
		all = append(all, s.schedules...)
	}
	return spread(all, p.limit)
}

func (p *pool) hasMessages(id string) bool {
	for _, term := range searchTerms {
		var found struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if !p.read("evidence", "/api/supervisor/evidence", query("q", term, "bot_id", id, "limit", "1"), &found) {
			return false
		}
		if len(found.Messages) > 0 {
			return true
		}
	}
	return false
}

func (p *pool) addBots(candidates []string, want int) {
	for _, id := range spread(candidates, want*probesPerSample) {
		if want == 0 {
			return
		}
		if !p.hasMessages(id) {
			continue
		}
		var page struct {
			Messages []struct {
				ID     string  `json:"id"`
				TurnID *string `json:"turn_id"`
			} `json:"messages"`
		}
		if !p.read("messages", "/api/bots/"+url.PathEscape(id)+"/messages", "limit=50", &page) || len(page.Messages) == 0 {
			continue
		}
		s := botSample{id: id}
		for _, m := range page.Messages {
			s.messages = append(s.messages, m.ID)
			p.names.hide(m.ID)
			if m.TurnID != nil {
				s.turn = *m.TurnID
				p.names.hide(s.turn)
			}
		}
		p.bots = append(p.bots, s)
		want--
	}
}

func (p *pool) talkingBots() []botSample {
	if p.botsRead {
		return p.bots
	}
	p.botsRead = true
	var deleted []string
	for _, s := range p.allProjects() {
		deleted = append(deleted, s.deletedBots...)
	}
	p.addBots(p.botIDs, p.limit)
	p.addBots(deleted, 1)
	return p.bots
}

func (p *pool) translations() (messages, projects []string, next string) {
	var list struct {
		Records []struct {
			MessageID *string `json:"message_id"`
			ProjectID *string `json:"project_id"`
		} `json:"records"`
		NextBefore *string `json:"next_before"`
	}
	p.read("translate records", "/api/translate-records", "limit=2", &list)
	if list.NextBefore != nil {
		next = *list.NextBefore
	}
	list.Records = nil
	p.read("translate records", "/api/translate-records", "limit=200", &list)
	for _, r := range list.Records {
		if r.MessageID != nil && !slices.Contains(messages, *r.MessageID) {
			messages = append(messages, *r.MessageID)
			p.names.hide(*r.MessageID)
		}
		if r.ProjectID != nil && !slices.Contains(projects, *r.ProjectID) {
			projects = append(projects, *r.ProjectID)
			p.names.hide(*r.ProjectID)
		}
	}
	return messages, projects, next
}

func (p *pool) assignments() (ids []string, next string) {
	var list struct {
		Assignments []struct {
			ID string `json:"id"`
		} `json:"assignments"`
		NextCursor *string `json:"next_cursor"`
	}
	p.read("assignments", "/api/supervisor/assignments", "limit=1", &list)
	if list.NextCursor != nil {
		next = *list.NextCursor
	}
	p.read("assignments", "/api/supervisor/assignments", "limit=500", &list)
	for _, a := range list.Assignments {
		ids = append(ids, a.ID)
		p.names.hide(a.ID)
	}
	return spread(ids, p.limit), next
}

func (p *pool) approvals() []string {
	var list struct {
		Approvals []struct {
			ID string `json:"id"`
		} `json:"approvals"`
	}
	p.read("approvals", "/api/supervisor/approvals", "", &list)
	var ids []string
	for _, a := range list.Approvals {
		ids = append(ids, a.ID)
		p.names.hide(a.ID)
	}
	return spread(ids, p.limit)
}

func (p *pool) triage() []triageSample {
	var list struct {
		Rows []struct {
			Kind    string `json:"kind"`
			Version string `json:"version"`
		} `json:"rows"`
	}
	p.read("release triage", "/api/release-triage", "", &list)
	var out []triageSample
	for _, r := range list.Rows {
		out = append(out, triageSample{r.Kind, r.Version})
		p.names.hide(r.Version)
	}
	return spread(out, p.limit)
}

func (p *pool) evidenceCursor() (term, next string) {
	for _, term := range searchTerms {
		var page struct {
			NextCursor *string `json:"next_cursor"`
		}
		if !p.read("evidence", "/api/supervisor/evidence", query("q", term, "limit", "1"), &page) {
			return term, ""
		}
		if page.NextCursor != nil {
			return term, *page.NextCursor
		}
	}
	return searchTerms[0], ""
}
