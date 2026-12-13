package github

import (
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	gh "github.com/Eden-Sun/agents-manager/godaemon/internal/github"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	group        = "github"
	defaultLimit = 30
)

var detector atomic.Pointer[gh.Detector]

func Configure(d *gh.Detector) bool {
	if d == nil || !d.Ready() {
		detector.Store(nil)
		return false
	}
	detector.Store(d)
	return true
}

func Reset() { detector.Store(nil) }

func init() {
	const base = "/api/projects/{id}"
	deps.RouteWrite(http.MethodPost, base+"/github/refresh", group, deps.UserAndBot, serve(refresh))
	deps.RouteGroup(base+"/submodules", group, deps.UserAndBot, serve(submodules))
	deps.RouteGroup(base+"/issues", group, deps.UserAndBot, serve(issues))
	deps.RouteGroup(base+"/issues/{number}", group, deps.UserAndBot, issueRoute(serve(issue)))
}

type endpoint func(r *http.Request, d *gh.Detector, projectID string) (body any, e *gh.Error, forward bool)

func serve(ep endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !axumbody.Path(w, r, "id") {
			return
		}
		d := detector.Load()
		projectID := r.PathValue("id")
		if d == nil {
			deps.Proxy(w, r)
			return
		}
		body, e, forward := ep(r, d, projectID)
		switch {
		case forward:
			deps.Proxy(w, r)
		case e != nil:
			writeError(w, e)
		default:
			writeJSON(w, http.StatusOK, body)
		}
	})
}

func writeError(w http.ResponseWriter, e *gh.Error) {
	switch e.Kind {
	case gh.ErrNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Msg})
	case gh.ErrBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Msg})
	case gh.ErrUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Msg})
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := serdejson.MarshalSorted(body)
	if err != nil {
		apierr.Upstream(err).Write(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

type query struct {
	state, q, repo *string
	limit          uint32
	refresh        bool
}

func parseQuery(r *http.Request) (query, *gh.Error) {
	out := query{limit: defaultLimit}
	var limit *uint32
	var refresh *string
	rej := axumjson.DecodeQuery(r, axumjson.Option("state", &out.state), axumjson.OptionU32("limit", &limit), axumjson.Option("q", &out.q),
		axumjson.Option("refresh", &refresh), axumjson.Option("repo", &out.repo))
	if rej.Status != 0 {
		return out, &gh.Error{Kind: gh.ErrBad, Msg: rej.Message}
	}
	if limit != nil {
		out.limit = *limit
	}
	out.refresh = flag(refresh)
	return out, nil
}

func flag(v *string) bool {
	if v == nil {
		return false
	}
	switch strings.TrimSpace(*v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func orEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func refresh(r *http.Request, d *gh.Detector, projectID string) (any, *gh.Error, bool) {
	if !d.CanEmit() {
		return nil, nil, true
	}
	info, e := d.Refresh(r.Context(), projectID)
	if e != nil {
		return nil, e, false
	}
	return map[string]any{"project_id": projectID, "github": info}, nil, false
}

func submodules(r *http.Request, d *gh.Detector, projectID string) (any, *gh.Error, bool) {
	q, e := parseQuery(r)
	if e != nil {
		return nil, e, false
	}
	p, e := d.LiveProject(r.Context(), projectID)
	if e != nil {
		return nil, e, false
	}
	subs, e := d.ListSubmodules(r.Context(), p, q.refresh)
	if e != nil {
		return nil, e, false
	}
	return map[string]any{"project_id": projectID, "submodules": subs}, nil, false
}

func issues(r *http.Request, d *gh.Detector, projectID string) (any, *gh.Error, bool) {
	q, e := parseQuery(r)
	if e != nil {
		return nil, e, false
	}
	state := orEmpty(q.state)
	if strings.TrimSpace(state) == "" {
		state = "open"
	}
	body, e := d.ListIssues(r.Context(), projectID, orEmpty(q.repo), state, q.limit, q.q, q.refresh)
	return body, e, false
}

func issue(r *http.Request, d *gh.Detector, projectID string) (any, *gh.Error, bool) {
	number, err := strconv.ParseUint(r.PathValue("number"), 10, 64)
	if err != nil {
		return nil, nil, true
	}
	q, e := parseQuery(r)
	if e != nil {
		return nil, e, false
	}
	body, e := d.GetIssue(r.Context(), projectID, orEmpty(q.repo), number)
	return body, e, false
}
