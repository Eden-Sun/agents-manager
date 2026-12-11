package core

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type KeepWarmSkipper interface {
	SkipRoute(ctx context.Context, botID string, skip bool) (bool, error)
}

type Compactor interface {
	Compact(ctx context.Context, botID string, expectedRunID *string) (prompt.LoginOut, error)
}

type SuggestionAccepter interface {
	Accept(ctx context.Context, botID, expectText string, expectRunID *string, clientRequestID string) (ports.PromptOut, error)
}

type TerminalClient interface {
	PaneRead(paneID, source string, lines uint32) (herdr.PaneRead, error)
	PaneReadANSI(paneID, source string, lines uint32) (herdr.PaneRead, error)
	PaneSize(paneID string) (herdr.LayoutPane, bool, error)
}

type TerminalSource interface {
	ClientForRun(ctx context.Context, run db.Run) (TerminalClient, bool)
}

const ansiDetectionRefusal = "format=ansi 不支援 source=detection，請改用 visible／recent／recent_unwrapped"

var terminalSources = []string{"visible", "recent", "recent_unwrapped", "detection"}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/keep-warm/skip", Group, deps.UserAndBot, ready(keepWarmSkip))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/compact", Group, deps.UserAndBot, ready(compactBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/suggestion/accept", Group, deps.UserOnly, ready(acceptSuggestion))
	deps.RouteGroup("/api/bots/{id}/terminal", Group, deps.UserAndBot, ready(getTerminal))
}

func keepWarmSkip(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var skip bool
	if !axumjson.Decode(r, map[string]axumjson.Field{"skip": {Dst: &skip, Required: true}}) {
		deps.Proxy(w, r)
		return
	}
	if rt.KeepWarm == nil {
		writeErr(w, notWired("keep_warm"))
		return
	}
	got, err := rt.KeepWarm.SkipRoute(r.Context(), r.PathValue("id"), skip)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keep_warm_skip": got})
}

func compactBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.Compact == nil {
		writeErr(w, notWired("compact"))
		return
	}
	out, err := rt.Compact.Compact(r.Context(), r.PathValue("id"), nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func acceptSuggestion(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var suggestion string
	var expect, given *string
	if !axumjson.Decode(r, map[string]axumjson.Field{
		"suggestion": {Dst: &suggestion, Required: true}, "expect_run_id": {Dst: &expect}, "client_request_id": {Dst: &given},
	}) {
		deps.Proxy(w, r)
		return
	}
	crid := db.NewULID()
	if t := trimmed(given); t != "" {
		var err error
		if crid, err = validateRequestID("client_request_id", t); err != nil {
			writeErr(w, err)
			return
		}
	}
	if rt.Suggest == nil {
		writeErr(w, notWired("suggestion_accept"))
		return
	}
	out, err := rt.Suggest.Accept(r.Context(), r.PathValue("id"), suggestion, expect, crid)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func lastQuery(q url.Values, key string) (string, bool) {
	v := q[key]
	if len(v) == 0 {
		return "", false
	}
	return v[len(v)-1], true
}

func parseU32(s string) (uint32, bool) {
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "+"), 10, 32)
	return uint32(n), err == nil
}

func getTerminal(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		deps.Proxy(w, r)
		return
	}
	out, err := terminal(r.Context(), rt, r.PathValue("id"), q)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func terminal(ctx context.Context, rt *Runtime, id string, q url.Values) (map[string]any, error) {
	if rt.Terminal == nil {
		return nil, notWired("terminal")
	}
	run, err := activeRun(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if run == nil {
		return nil, notFound("run")
	}
	if run.PaneID == nil {
		return nil, notFound("pane")
	}
	pane := *run.PaneID
	source, ok := lastQuery(q, "source")
	if !ok {
		source = "visible"
	}
	if !slices.Contains(terminalSources, source) {
		return nil, bad("bad source")
	}
	lines := uint32(200)
	if s, ok := lastQuery(q, "lines"); ok {
		if n, ok := parseU32(s); ok {
			lines = min(max(n, 1), 2000)
		}
	}
	ansi := false
	if f, ok := lastQuery(q, "format"); ok {
		switch f {
		case "text":
		case "ansi":
			ansi = true
		default:
			return nil, bad("bad format")
		}
	}
	if ansi && source == "detection" {
		return nil, bad(ansiDetectionRefusal)
	}
	client, ok := rt.Terminal.ClientForRun(ctx, *run)
	if !ok {
		return nil, upMsg(fmt.Sprintf("no Herdr session is available for run `%s`", run.ID))
	}
	read := client.PaneRead
	if ansi {
		read = client.PaneReadANSI
	}
	got, err := read(pane, source, lines)
	if err != nil {
		return nil, up(err)
	}
	var columns, rows any
	if size, ok, err := client.PaneSize(pane); err == nil && ok {
		columns, rows = size.Width, size.Height
	}
	body := map[string]any{
		"bot_id": id, "run_id": run.ID, "pane_id": pane,
		"source": got.Source, "text": got.Text, "revision": got.Revision, "truncated": got.Truncated,
		"agent_status": run.AgentStatus,
		"columns":      columns, "rows": rows,
	}
	if ansi {
		body["format"] = "ansi"
	}
	return body, nil
}
