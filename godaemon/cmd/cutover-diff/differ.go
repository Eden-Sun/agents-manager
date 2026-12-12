package main

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

const (
	servedByGo       = "go"
	unstableRetries  = 3
	defaultRetryWait = 250 * time.Millisecond

	outcomeSame        = "same"
	outcomeSemantic    = "semantic_same"
	outcomeDiff        = "diff"
	outcomeUnstable    = "unstable"
	outcomeNotServed   = "not_served_by_go"
	outcomeForwarded   = "forwarded"
	outcomeError       = "error"
	reasonRejected     = "credential_rejected"
	reasonMisdirected  = "rust_url_answers_as_go"
	reasonRustFailing  = "rust_5xx"
	reasonOutOfTimeRun = "out_of_time"
)

type differ struct {
	rust, goSide *client
	names        *namer
	samples      int
	skipServedBy bool
	retryWait    time.Duration
}

func newDiffer(rust, goSide *client, samples int) *differ {
	return &differ{rust: rust, goSide: goSide, names: newNamer(), samples: samples, retryWait: defaultRetryWait}
}

type verdict struct {
	outcome     string
	reason      string
	differences []difference
	rust        reply
	servedByGo  bool
}

func (d *differ) run(ctx context.Context, routes []route) *report {
	rep := &report{ServedByChecked: !d.skipServedBy}
	p := &pool{ctx: ctx, rust: d.rust, names: d.names, limit: d.samples}
	for _, r := range routes {
		rr := &routeReport{Batch: r.batch, Route: r.pattern}
		rep.Routes = append(rep.Routes, rr)
		requests := r.build(r, p)
		before := d.rust.sent + d.goSide.sent
		for _, q := range requests {
			if ctx.Err() != nil {
				rr.Incomplete = true
				break
			}
			v := d.judge(ctx, q)
			rr.record(q, v, r.list)
		}
		rr.Incomplete = rr.Incomplete || ctx.Err() != nil
		rr.Requests = d.rust.sent + d.goSide.sent - before
		rr.NoSample = rr.Samples == 0
		rr.NoGoSample = !d.skipServedBy && !rr.NoSample && rr.GoSamples == 0
		rr.Passed = !rr.Incomplete && !rr.NoSample && !rr.NoGoSample && rr.Diff+rr.Unstable+rr.NotServedByGo+rr.Errors == 0
	}
	rep.SamplingErrors = p.problems
	rep.finish()
	return rep
}

func (d *differ) judge(ctx context.Context, q request) verdict {
	var last verdict
	for attempt := range 1 + unstableRetries {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return verdict{outcome: outcomeError, reason: reasonOutOfTimeRun}
			case <-time.After(d.retryWait * time.Duration(attempt)):
			}
		}
		var again bool
		if last, again = d.round(ctx, q); !again {
			return last
		}
	}
	return last
}

func (d *differ) round(ctx context.Context, q request) (verdict, bool) {
	first, problem := d.rust.get(ctx, q.principal, q.path, q.query)
	if problem != "" {
		return verdict{outcome: outcomeError, reason: "rust_" + problem}, true
	}
	goReply, problem := d.goSide.get(ctx, q.principal, q.path, q.query)
	if problem != "" {
		return verdict{outcome: outcomeError, reason: "go_" + problem}, true
	}
	second, problem := d.rust.get(ctx, q.principal, q.path, q.query)
	if problem != "" {
		return verdict{outcome: outcomeError, reason: "rust_" + problem}, true
	}
	if first.servedBy != "" || second.servedBy != "" {
		return verdict{outcome: outcomeError, reason: reasonMisdirected}, false
	}
	if first.status >= http.StatusInternalServerError || second.status >= http.StatusInternalServerError {
		return verdict{outcome: outcomeError, reason: reasonRustFailing}, true
	}
	if q.principal == asUser && (rejected(first) || rejected(second)) {
		return verdict{outcome: outcomeError, reason: reasonRejected}, false
	}
	if same, moving := compare(first, second, d.names); same == different {
		return verdict{outcome: outcomeUnstable, differences: moving}, true
	}
	served := goReply.servedBy == servedByGo
	if !served && !q.forwarded && !d.skipServedBy {
		return verdict{outcome: outcomeNotServed, rust: first}, false
	}
	same, found := compare(first, goReply, d.names)
	v := verdict{outcome: outcomeSame, rust: first, servedByGo: served}
	switch {
	case same == different:
		v.outcome, v.differences = outcomeDiff, found
	case q.forwarded && !served:
		v.outcome = outcomeForwarded
	case same == sameMeaning:
		v.outcome = outcomeSemantic
	}
	return v, false
}

func rejected(r reply) bool {
	return r.status == http.StatusUnauthorized || r.status == http.StatusForbidden
}

func hasContent(body []byte, field string) bool {
	if field == "" {
		return true
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	value := string(top[field])
	return value != "" && value != "null" && value != "[]"
}
