package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const b3Seed = `
INSERT INTO schedules(id,project_id,bot_id,name,prompt,mode,tz,spec_json,created_at,updated_at,code_no) VALUES('b3-own','b7-p','b7-b','own-schedule','p','daily','UTC','{}','t','t',1),('b3-far','b1-far','b1-stranger','far-schedule','p','daily','UTC','{}','t','t',2);
INSERT INTO ledger_items(id,project_id,code_no,title,created_at,updated_at) VALUES('b3-l1','b7-p',1,'own-item','t','t'),('b3-l2','b1-far',1,'far-item','t','t');
INSERT INTO lineage_sessions(id,project_id,line,session_id,created_at,updated_at) VALUES('b3-s1','b7-p','own-line','own-session','t','t'),('b3-s2','b1-far','far-line','far-session','t','t');
`

func b3Core(t *testing.T) *b1Env {
	t.Helper()
	e := b1Core(t)
	apibotExec(t, e.c, b3Seed)
	return e
}

func TestAChildReadsItsOwnScopeAndNothingElse(t *testing.T) {
	e := b3Core(t)
	for _, tc := range []struct {
		own, far, shows string
	}{
		{"/api/projects/b7-p/peers", "/api/projects/b1-far/peers", "b7-b"},
		{"/api/projects/b7-p/ledger", "/api/projects/b1-far/ledger", "own-item"},
		{"/api/projects/b7-p/lineage", "/api/projects/b1-far/lineage", "own-line"},
		{"/api/projects/b7-p/lineage/stats", "/api/projects/b1-far/lineage/stats", ""},
		{"/api/projects/b7-p/schedules", "/api/projects/b1-far/schedules", "own-schedule"},
		{"/api/schedules/b3-own", "/api/schedules/b3-far", "own-schedule"},
		{"/api/schedules/S1", "/api/schedules/S2", "own-schedule"},
		{"/api/schedules/b3-own/history", "/api/schedules/b3-far/history", ""},
	} {
		w := e.as(b1Proof(), http.MethodGet, tc.own)
		if body := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(body, tc.shows) || strings.Contains(body, "far") || strings.Contains(body, "stranger") {
			t.Errorf("%s: %d %s", tc.own, w.Code, body)
		}
		if w := e.as(b1Proof(), http.MethodGet, tc.far); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "far-") {
			t.Errorf("%s: %d %s", tc.far, w.Code, w.Body)
		}
	}
	if len(e.upstream()) != 0 {
		t.Errorf("forwarded %v", e.upstream())
	}
}

func TestTheStateAChildSeesHoldsOnlyItself(t *testing.T) {
	e := b3Core(t)
	w := e.as(b1Proof(), http.MethodGet, "/api/state")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var bots []string
	projects, _ := e.json(w)["projects"].([]any)
	for _, p := range projects {
		for _, b := range p.(map[string]any)["bots"].([]any) {
			bots = append(bots, b.(map[string]any)["id"].(string))
		}
	}
	if fmt.Sprint(bots) != "[b1-kid]" {
		t.Errorf("the child sees %v", bots)
	}
	for _, hidden := range []string{"b1-stranger", "b1-far", "b1-kin", "b7-token", "b1-kid-token"} {
		if strings.Contains(w.Body.String(), hidden) {
			t.Errorf("the state names %s:\n%s", hidden, w.Body)
		}
	}
}

func TestAChildIsToldToRetryWhenItsScopeCannotBeRead(t *testing.T) {
	for _, tc := range []struct{ table, path string }{
		{"shared_bots", "/api/projects/b7-p/schedules"},
		{"schedules", "/api/schedules/b3-own"},
		{"schedules", "/api/schedules/S1"},
		{"child_credentials", "/api/state"},
		{"runs", "/api/projects/b7-p/ledger"},
		{"projects", "/api/projects/b7-p/lineage"},
		{"bots", "/api/projects/b7-p/peers"},
	} {
		t.Run(tc.table+tc.path, func(t *testing.T) {
			e := b3Core(t)
			if w := e.as(b1Proof(), http.MethodGet, tc.path); w.Code != http.StatusOK {
				t.Fatalf("before: %d %s", w.Code, w.Body)
			}
			l3DDL(t, e.c, "ALTER TABLE "+tc.table+" RENAME TO b3_away")
			w := e.as(b1Proof(), http.MethodGet, tc.path)
			l3DDL(t, e.c, "ALTER TABLE b3_away RENAME TO "+tc.table)
			if w.Code != http.StatusServiceUnavailable || e.state() != "active" {
				t.Errorf("%d %s, credential %s", w.Code, w.Body, e.state())
			}
		})
	}
}
