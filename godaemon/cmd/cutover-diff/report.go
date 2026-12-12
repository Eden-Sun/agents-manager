package main

import (
	"fmt"
	"io"
	"net/http"
	"text/tabwriter"
)

type finding struct {
	Request     string       `json:"request"`
	Outcome     string       `json:"outcome"`
	Reason      string       `json:"reason,omitempty"`
	Differences []difference `json:"differences,omitempty"`
}

type counts struct {
	Requests      int `json:"requests"`
	Cases         int `json:"cases"`
	Samples       int `json:"samples"`
	GoSamples     int `json:"go_samples"`
	Same          int `json:"same"`
	SemanticSame  int `json:"semantic_same"`
	Diff          int `json:"diff"`
	Unstable      int `json:"unstable"`
	NotServedByGo int `json:"not_served_by_go"`
	Forwarded     int `json:"forwarded"`
	Errors        int `json:"errors"`
}

type routeReport struct {
	Batch string `json:"batch"`
	Route string `json:"route"`
	counts
	NoSample    bool      `json:"no_sample"`
	NoGoSample  bool      `json:"no_go_sample"`
	EmptyData   bool      `json:"empty_data"`
	Incomplete  bool      `json:"incomplete"`
	Passed      bool      `json:"passed"`
	Findings    []finding `json:"findings,omitempty"`
	sawAnything bool
}

type report struct {
	Passed          bool           `json:"passed"`
	ServedByChecked bool           `json:"served_by_checked"`
	SamplingErrors  []string       `json:"sampling_errors,omitempty"`
	Total           counts         `json:"total"`
	Routes          []*routeReport `json:"routes"`
}

func (rr *routeReport) record(q request, v verdict, list string) {
	rr.Cases++
	passed := true
	switch v.outcome {
	case outcomeSame:
		rr.Same++
	case outcomeSemantic:
		rr.SemanticSame++
	case outcomeForwarded:
		rr.Forwarded++
	case outcomeDiff:
		rr.Diff++
		passed = false
	case outcomeUnstable:
		rr.Unstable++
		passed = false
	case outcomeNotServed:
		rr.NotServedByGo++
		passed = false
	default:
		rr.Errors++
		passed = false
	}
	if !passed {
		rr.Findings = append(rr.Findings, finding{Request: q.label, Outcome: v.outcome, Reason: v.reason, Differences: v.differences})
	}
	if q.real && v.rust.status == http.StatusOK {
		rr.Samples++
		if v.servedByGo {
			rr.GoSamples++
		}
		rr.sawAnything = rr.sawAnything || hasContent(v.rust.body, list)
	}
}

func (rep *report) finish() {
	rep.Passed = len(rep.SamplingErrors) == 0 && len(rep.Routes) > 0
	for _, rr := range rep.Routes {
		rr.EmptyData = rr.Samples > 0 && !rr.sawAnything
		rep.Passed = rep.Passed && rr.Passed
		t, c := &rep.Total, rr.counts
		t.Requests += c.Requests
		t.Cases += c.Cases
		t.Samples += c.Samples
		t.GoSamples += c.GoSamples
		t.Same += c.Same
		t.SemanticSame += c.SemanticSame
		t.Diff += c.Diff
		t.Unstable += c.Unstable
		t.NotServedByGo += c.NotServedByGo
		t.Forwarded += c.Forwarded
		t.Errors += c.Errors
	}
}

func (rep *report) writeText(out io.Writer) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	row := func(name string, c counts, note string) {
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", name, c.Requests, c.Cases, c.Samples, c.GoSamples,
			c.Same, c.SemanticSame, c.Diff, c.Unstable, c.NotServedByGo, c.Forwarded, c.Errors, note)
	}
	fmt.Fprintln(w, "route\trequests\tcases\tsamples\tgo_samples\tsame\tsemantic\tdiff\tunstable\tnot_go\tforwarded\terrors\tresult")
	for _, rr := range rep.Routes {
		row(rr.Route, rr.counts, rr.note())
	}
	row("total", rep.Total, passWord(rep.Passed))
	_ = w.Flush()
	if !rep.ServedByChecked {
		fmt.Fprintln(out, "note: X-AM-Served-By was not checked (isolated test only)")
	}
	for _, problem := range rep.SamplingErrors {
		fmt.Fprintln(out, "sampling error:", problem)
	}
	for _, rr := range rep.Routes {
		for _, f := range rr.Findings {
			fmt.Fprintf(out, "%s [%s] %s %s\n", rr.Route, f.Request, f.Outcome, f.Reason)
			for _, d := range f.Differences {
				fmt.Fprintf(out, "    %s\n", d.text())
			}
		}
	}
}

func passWord(passed bool) string {
	if passed {
		return "pass"
	}
	return "FAIL"
}

func (rr *routeReport) note() string {
	note := passWord(rr.Passed)
	if rr.NoSample {
		note += " no_sample"
	}
	if rr.NoGoSample {
		note += " no_go_sample"
	}
	if rr.Incomplete {
		note += " incomplete"
	}
	if rr.EmptyData {
		note += " empty_data"
	}
	return note
}

func (d difference) text() string {
	out := d.Path + " " + d.Kind
	side := func(name, kind string, size *int, status int) {
		switch {
		case status != 0:
			out += fmt.Sprintf(" %s=%d", name, status)
		case size != nil && kind != "":
			out += fmt.Sprintf(" %s=%s(%d)", name, kind, *size)
		case size != nil:
			out += fmt.Sprintf(" %s=(%d)", name, *size)
		case kind != "":
			out += fmt.Sprintf(" %s=%s", name, kind)
		}
	}
	side("rust", d.RustType, d.RustLen, d.RustStatus)
	side("go", d.GoType, d.GoLen, d.GoStatus)
	if d.Count > 1 {
		out += fmt.Sprintf(" x%d", d.Count)
	}
	return out
}
