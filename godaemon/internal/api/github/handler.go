package github

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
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
		d := detector.Load()
		projectID := r.PathValue("id")
		if d == nil || !utf8.ValidString(projectID) {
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

func parseQuery(r *http.Request) (query, bool) {
	out := query{limit: defaultLimit}
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return out, false
	}
	one := func(name string) (*string, bool) {
		v := vals[name]
		switch {
		case len(v) == 0:
			return nil, true
		case len(v) > 1 || !utf8.ValidString(v[0]):
			return nil, false
		}
		return &v[0], true
	}
	var limit, refresh *string
	for _, f := range []struct {
		name string
		dst  **string
	}{{"state", &out.state}, {"limit", &limit}, {"q", &out.q}, {"refresh", &refresh}, {"repo", &out.repo}} {
		v, ok := one(f.name)
		if !ok {
			return out, false
		}
		*f.dst = v
	}
	if limit != nil {
		n, err := strconv.ParseUint(*limit, 10, 32)
		if err != nil {
			return out, false
		}
		out.limit = uint32(n)
	}
	out.refresh = flag(refresh)
	return out, true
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
	q, ok := parseQuery(r)
	if !ok {
		return nil, nil, true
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
	q, ok := parseQuery(r)
	if !ok {
		return nil, nil, true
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
	q, ok := parseQuery(r)
	if !ok {
		return nil, nil, true
	}
	body, e := d.GetIssue(r.Context(), projectID, orEmpty(q.repo), number)
	return body, e, false
}
