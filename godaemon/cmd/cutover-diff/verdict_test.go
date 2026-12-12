package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type canned struct {
	status int
	ctype  string
	body   string
}

func (c canned) reply() reply {
	out := reply{status: c.status, contentType: c.ctype, body: []byte(c.body)}
	if out.status == 0 {
		out.status = http.StatusOK
	}
	if out.contentType == "" {
		out.contentType = "application/json"
	}
	return out
}

func (c canned) write(w http.ResponseWriter) {
	r := c.reply()
	w.Header().Set("Content-Type", r.contentType)
	w.WriteHeader(r.status)
	_, _ = w.Write(r.body)
}

func TestCompare(t *testing.T) {
	text := "text/plain; charset=utf-8"
	cases := []struct {
		name         string
		rust, golang canned
		want         sameness
		diffs        []string
	}{
		{"same bytes", canned{body: `{"a":1}`}, canned{body: `{"a":1}`}, sameBytes, nil},
		{"whitespace only", canned{body: `{"a":1}`}, canned{body: "{ \"a\" : 1 }\n"}, sameMeaning, nil},
		{"key order", canned{body: `{"a":1,"b":2}`}, canned{body: `{"b":2,"a":1}`}, sameMeaning, nil},
		{"string escapes", canned{body: `{"a":"中<"}`}, canned{body: `{"a":"\u4e2d\u003c"}`}, sameMeaning, nil},
		{"big integer last digit", canned{body: `{"a":9007199254740993}`}, canned{body: `{"a":9007199254740992}`}, different, []string{"$.<key#1> value rust=number go=number"}},
		{"long fraction last digit", canned{body: `{"a":0.12345678901234567891}`}, canned{body: `{"a":0.12345678901234567892}`}, different, []string{"$.<key#1> value rust=number go=number"}},
		{"number spelling", canned{body: `[1.0,100,1e-7,0.0,-0.50]`}, canned{body: `[1,1e2,1E-07,0,-5e-1]`}, sameMeaning, nil},
		{"huge exponents", canned{body: `[1e999999999999999999999]`}, canned{body: `[1e999999999999999999998]`}, different, []string{"$[] value rust=number go=number"}},
		{"sign", canned{body: `[1]`}, canned{body: `[-1]`}, different, []string{"$[] value rust=number go=number"}},
		{"null against missing", canned{body: `{"a":null,"b":1}`}, canned{body: `{"b":1}`}, different, []string{"$.<key#1> missing_in_go rust=null"}},
		{"extra field", canned{body: `{}`}, canned{body: `{"a":"xyz"}`}, different, []string{"$.<key#1> extra_in_go go=string(3)"}},
		{"null against empty string", canned{body: `{"a":null}`}, canned{body: `{"a":""}`}, different, []string{"$.<key#1> type rust=null go=string(0)"}},
		{"number against string", canned{body: `{"a":1}`}, canned{body: `{"a":"1"}`}, different, []string{"$.<key#1> type rust=number go=string(1)"}},
		{"string length", canned{body: `{"a":"中文"}`}, canned{body: `{"a":"中文字"}`}, different, []string{"$.<key#1> length rust=string(2) go=string(3)"}},
		{"string value", canned{body: `{"a":"ab"}`}, canned{body: `{"a":"ac"}`}, different, []string{"$.<key#1> value rust=string(2) go=string(2)"}},
		{"bool value", canned{body: `{"a":true}`}, canned{body: `{"a":false}`}, different, []string{"$.<key#1> value rust=bool go=bool"}},
		{"array length", canned{body: `{"a":[1,2]}`}, canned{body: `{"a":[1]}`}, different, []string{"$.<key#1> length rust=array(2) go=array(1)"}},
		{"array order", canned{body: `[1,2]`}, canned{body: `[2,1]`}, different, []string{"$[] value rust=number go=number x2"}},
		{"duplicate key dropped", canned{body: `{"a":1,"a":2}`}, canned{body: `{"a":2}`}, different, []string{"$.<key#1> duplicate_key rust=(2) go=(1)"}},
		{"duplicate key first value", canned{body: `{"a":1,"a":2}`}, canned{body: `{"a":3,"a":2}`}, different, []string{"$.<key#1> value rust=number go=number"}},
		{"duplicate key kept", canned{body: `{"a":1,"a":2}`}, canned{body: `{"a":1, "a":2}`}, sameMeaning, nil},
		{"lone surrogate", canned{body: `{"a":"\ud800"}`}, canned{body: `{"a":"\ufffd"}`}, different, []string{"$body bytes rust=(14) go=(14)"}},
		{"invalid utf-8", canned{body: "{\"a\":\"\xff\"}"}, canned{body: "{\"a\":\"\xfe\"}"}, different, []string{"$body bytes rust=(9) go=(9)"}},
		{"trailing data", canned{body: `{}`}, canned{body: `{} {}`}, different, []string{"$body bytes rust=(2) go=(5)"}},
		{"empty against json", canned{body: `{}`}, canned{body: ``}, different, []string{"$body bytes rust=(2) go=(0)"}},
		{"plain text same", canned{ctype: text, body: "bad"}, canned{ctype: text, body: "bad"}, sameBytes, nil},
		{"plain text newline", canned{ctype: text, body: "bad"}, canned{ctype: text, body: "bad\n"}, different, []string{"$body bytes rust=(3) go=(4)"}},
		{"plain text that looks like json", canned{ctype: text, body: "1"}, canned{ctype: text, body: "1 "}, different, []string{"$body bytes rust=(1) go=(2)"}},
		{"content type only", canned{body: `{}`}, canned{ctype: text, body: `{}`}, different, []string{"$content_type content_type rust=application/json go=" + text}},
		{"401 against 403", canned{status: 401, body: `{"e":1}`}, canned{status: 403, body: `{"e":1}`}, different, []string{"$status status rust=401 go=403"}},
		{"status and body", canned{status: 404, body: `{"e":1}`}, canned{body: `{"e":"x"}`}, different, []string{"$status status rust=404 go=200", "$.<key#1> type rust=number go=string(1)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, found := compare(c.rust.reply(), c.golang.reply(), newNamer())
			var texts []string
			for _, d := range found {
				texts = append(texts, d.text())
			}
			if got != c.want || strings.Join(texts, "\n") != strings.Join(c.diffs, "\n") {
				t.Fatalf("got %v %q, want %v %q", got, texts, c.want, c.diffs)
			}
		})
	}
}

func TestKeysThatCouldBeDataAreAliased(t *testing.T) {
	names := newNamer()
	names.hide("owner")
	a := canned{body: `{"01ABC":1,"owner":1,"Upper":1,"project_id":1,"detail":{"botname":1},"spec":{"01ABC":1}}`}.reply()
	b := canned{body: `{"01ABC":2,"owner":2,"Upper":2,"project_id":2,"detail":{"botname":2},"spec":{"01ABC":2}}`}.reply()
	_, found := compare(a, b, names)
	var paths []string
	for _, d := range found {
		paths = append(paths, d.Path)
	}
	if got, want := strings.Join(paths, " "), "$.<key#1> $.<key#2> $.detail.<key#3> $.<key#4> $.project_id $.spec.<key#1>"; got != want {
		t.Fatalf("paths %s, want %s", got, want)
	}
}

func plainRequest() request {
	return request{label: "plain", path: "/api/drafts", real: true}
}

func TestVerdicts(t *testing.T) {
	always := func(c canned) func(int) canned { return func(int) canned { return c } }
	counting := func(stableFrom int) func(int) canned {
		return func(n int) canned {
			return canned{body: strings.Repeat(" ", 1) + `{"n":` + strings.Repeat("1", min(n, stableFrom)) + `}`}
		}
	}
	ok := canned{body: `{"n":1}`}
	cases := []struct {
		name       string
		rust, goFn func(int) canned
		who        principal
		forwarded  bool
		noHeader   bool
		skipHeader bool
		want       string
		reason     string
		rounds     int
	}{
		{name: "same", rust: always(ok), goFn: always(ok), want: outcomeSame, rounds: 1},
		{name: "semantic", rust: always(ok), goFn: always(canned{body: `{"n": 1}`}), want: outcomeSemantic, rounds: 1},
		{name: "diff is not retried", rust: always(ok), goFn: always(canned{body: `{"n":2}`}), want: outcomeDiff, rounds: 1},
		{name: "go 500", rust: always(ok), goFn: always(canned{status: 500, body: `{"n":1}`}), want: outcomeDiff, rounds: 1},
		{name: "rust keeps changing", rust: counting(99), goFn: always(ok), want: outcomeUnstable, rounds: 4},
		{name: "rust settles", rust: counting(3), goFn: always(canned{body: ` {"n":111}`}), want: outcomeSame, rounds: 2},
		{name: "rust settles and go differs", rust: counting(3), goFn: always(ok), want: outcomeDiff, rounds: 2},
		{name: "no header", rust: always(ok), goFn: always(ok), noHeader: true, want: outcomeNotServed, rounds: 1},
		{name: "no header and different", rust: always(ok), goFn: always(canned{body: `{"n":2}`}), noHeader: true, want: outcomeNotServed, rounds: 1},
		{name: "header check skipped", rust: always(ok), goFn: always(ok), noHeader: true, skipHeader: true, want: outcomeSame, rounds: 1},
		{name: "header check skipped and different", rust: always(ok), goFn: always(canned{body: `{"n":2}`}), noHeader: true, skipHeader: true, want: outcomeDiff, rounds: 1},
		{name: "forwarded", rust: always(canned{status: 401}), goFn: always(canned{status: 401}), who: asNobody, forwarded: true, noHeader: true, want: outcomeForwarded, rounds: 1},
		{name: "forwarded but different", rust: always(canned{status: 401}), goFn: always(canned{status: 403}), who: asNobody, forwarded: true, noHeader: true, want: outcomeDiff, rounds: 1},
		{name: "declared forwarded but go answered", rust: always(canned{status: 401}), goFn: always(canned{status: 401}), who: asNobody, forwarded: true, want: outcomeSame, rounds: 1},
		{name: "401 against 403", rust: always(canned{status: 401}), goFn: always(canned{status: 403}), who: asWrongToken, want: outcomeDiff, rounds: 1},
		{name: "credential rejected", rust: always(canned{status: 401}), goFn: always(canned{status: 401}), want: outcomeError, reason: reasonRejected, rounds: 1},
		{name: "rust failing", rust: always(canned{status: 503}), goFn: always(canned{status: 503}), want: outcomeError, reason: reasonRustFailing, rounds: 4},
		{name: "redirect is not followed", rust: always(canned{status: 302}), goFn: always(canned{status: 302}), want: outcomeSame, rounds: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rust, goSide := newSide(t, false), newSide(t, true)
			answer := func(fn func(int) canned) func(http.ResponseWriter, *http.Request, int) bool {
				return func(w http.ResponseWriter, _ *http.Request, n int) bool {
					if c.noHeader {
						w.Header().Del(servedByHeader)
					}
					w.Header().Set("Location", "/api/state")
					fn(n).write(w)
					return true
				}
			}
			rust.override, goSide.override = answer(c.rust), answer(c.goFn)
			if c.forwarded && !c.noHeader {
				inner := goSide.override
				goSide.override = func(w http.ResponseWriter, r *http.Request, n int) bool {
					w.Header().Set(servedByHeader, servedByGo)
					return inner(w, r, n)
				}
			}
			d := testDiffer(t, rust, goSide)
			d.skipServedBy = c.skipHeader
			q := plainRequest()
			q.principal, q.forwarded = c.who, c.forwarded
			v := d.judge(context.Background(), q)
			if v.outcome != c.want || v.reason != c.reason {
				t.Fatalf("got %s/%s, want %s/%s", v.outcome, v.reason, c.want, c.reason)
			}
			if rust.total() != 2*c.rounds || goSide.total() != c.rounds {
				t.Fatalf("%d Rust and %d Go requests for %d rounds", rust.total(), goSide.total(), c.rounds)
			}
		})
	}
}

func TestRustURLThatAnswersAsGoIsAnError(t *testing.T) {
	both := newSide(t, true)
	d := testDiffer(t, both, newSide(t, true))
	q := plainRequest()
	if v := d.judge(context.Background(), q); v.outcome != outcomeError || v.reason != reasonMisdirected {
		t.Fatalf("%+v", v)
	}
}

func TestTransportProblems(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	for name, c := range map[string]struct {
		override func(http.ResponseWriter, *http.Request, int) bool
		reason   string
	}{
		"slow": {func(_ http.ResponseWriter, r *http.Request, _ int) bool {
			select {
			case <-hang:
			case <-r.Context().Done():
			}
			return true
		}, "go_timeout"},
		"cut short": {func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "{")
			return true
		}, "go_connection_closed"},
		"too large": {func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			chunk := make([]byte, 1<<20)
			for range maxBodyBytes>>20 + 1 {
				if _, err := w.Write(chunk); err != nil {
					return true
				}
			}
			return true
		}, "go_body_too_large"},
	} {
		t.Run(name, func(t *testing.T) {
			rust, goSide := newSide(t, false), newSide(t, true)
			goSide.override = c.override
			d := testDiffer(t, rust, goSide)
			if name == "slow" {
				d.goSide.http.Timeout = 50 * time.Millisecond
			}
			q := plainRequest()
			if v := d.judge(context.Background(), q); v.outcome != outcomeError || v.reason != c.reason {
				t.Fatalf("got %s/%s, want %s", v.outcome, v.reason, c.reason)
			}
		})
	}
}

func TestRunningOutOfTimeIsNotAPass(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	slow := func(http.ResponseWriter, *http.Request, int) bool {
		time.Sleep(20 * time.Millisecond)
		return false
	}
	rust.override, goSide.override = slow, slow
	o := runTool(t, rust, goSide, "--max-duration", "300ms", "--routes", "/api/model-mode,/api/panes,/api/supervisor/leases")
	if o.code != exitFail || o.rep.Passed || len(o.rep.Routes) != 3 {
		t.Fatalf("exit %d\n%s", o.code, o.stdout)
	}
	last := o.route(t, "/api/supervisor/leases")
	if !last.Incomplete || last.Passed {
		t.Fatalf("%+v", last)
	}
	assertNothingSensitive(t, o)
}

func TestARouteWithoutSamplesIsNotAPass(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	for _, s := range []*fakeSide{rust, goSide} {
		s.bodies["/api/projects/"+projectID+"/schedules"] = `{"schedules":[]}`
	}
	o := runTool(t, rust, goSide, "--routes", "/api/schedules/{id},/api/projects/{id}/schedules")
	if o.code != exitFail || o.rep.Passed {
		t.Fatalf("exit %d\n%s", o.code, o.stdout)
	}
	if r := o.route(t, "/api/schedules/{id}"); !r.NoSample || r.Passed || r.Samples != 0 || r.Diff != 0 || r.Same == 0 {
		t.Fatalf("%+v", r)
	}
	if r := o.route(t, "/api/projects/{id}/schedules"); r.NoSample || !r.Passed || !r.EmptyData {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(o.stdout, "no_sample") || !strings.Contains(o.stdout, "empty_data") {
		t.Fatal(o.stdout)
	}
}

func TestABrokenSampleSourceIsNotAPass(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	rust.override = func(w http.ResponseWriter, r *http.Request, _ int) bool {
		if r.URL.Path != "/api/projects/"+projectID+"/panes" {
			return false
		}
		canned{status: 502}.write(w)
		return true
	}
	o := runTool(t, rust, goSide, "--routes", "/api/projects/{id}/schedules")
	if r := o.route(t, "/api/projects/{id}/schedules"); !r.Passed || o.code != exitFail || o.rep.Passed {
		t.Fatalf("exit %d\n%s", o.code, o.stdout)
	}
	if len(o.rep.SamplingErrors) != 1 || o.rep.SamplingErrors[0] != "project panes: unexpected_status" {
		t.Fatalf("%v", o.rep.SamplingErrors)
	}
}

func TestBotsWithoutMessagesAreNeverAsked(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	rust.override = func(w http.ResponseWriter, r *http.Request, _ int) bool {
		if r.URL.Path != "/api/supervisor/evidence" {
			return false
		}
		canned{body: `{"messages":[],"next_cursor":null}`}.write(w)
		return true
	}
	o := runTool(t, rust, goSide, "--routes", "1C")
	if r := o.route(t, "/api/bots/{id}/messages"); !r.NoSample || r.Passed {
		t.Fatalf("%+v", r)
	}
	for uri := range rust.seen {
		if strings.Contains(uri, liveBot+"/messages") || strings.Contains(uri, deletedBot+"/messages") {
			t.Errorf("asked Rust for the messages of a bot that may have no conversation row")
		}
	}
}

func TestRequestsReachTheServerExactlyAsWritten(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	runTool(t, rust, goSide)
	for _, uri := range []string{
		"/api/panes?unowned=1&unowned=0",
		"/api/schedules/%FF",
		"/api/schedules/no%2Fsuch",
		"/api/schedules/%30" + scheduleID[1:],
		"/api/supervisor/evidence?q=100%",
		"/api/supervisor/evidence?q=x;y",
		"/api/supervisor/evidence?limit=abc",
		"/api/supervisor/assignments?%6Cimit=1",
		"/api/bots/" + liveBot + "/messages?limit=99999999999999999999",
	} {
		if rust.seen[uri] != 2 || goSide.seen[uri] != 1 {
			t.Errorf("%s: %d Rust and %d Go requests", uri, rust.seen[uri], goSide.seen[uri])
		}
	}
}
