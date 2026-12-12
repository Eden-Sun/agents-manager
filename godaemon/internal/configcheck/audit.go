package configcheck

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type httpCallerKey struct{}

func WithHTTPCaller(ctx context.Context, desc string) context.Context {
	return context.WithValue(ctx, httpCallerKey{}, desc)
}

func HTTPCaller(ctx context.Context) string {
	if ctx != nil {
		if s, ok := ctx.Value(httpCallerKey{}).(string); ok {
			return s
		}
	}
	return "-"
}

func DescribeRequest(r *http.Request, verifiedBot, verifiedService *string) string {
	header := func(name string) string {
		vals := r.Header.Values(name)
		if len(vals) == 0 || !visibleASCII(vals[0]) {
			return "-"
		}
		return firstRunes(vals[0], 160)
	}
	peer := r.RemoteAddr
	if peer == "" {
		peer = "-"
	}
	orDash := func(p *string) string {
		if p == nil {
			return "-"
		}
		return *p
	}
	return r.Method + " " + r.URL.Path +
		" peer=" + peer +
		" ua=" + header("User-Agent") +
		" origin=" + header("Origin") +
		" referer=" + refererOrigin(r.Header.Get("Referer")) +
		" bot=" + orDash(verifiedBot) +
		" service=" + orDash(verifiedService) +
		" caller_self_reported=" + header("X-AM-Caller")
}

func refererOrigin(raw string) string {
	if !visibleASCII(raw) {
		return "-"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" {
		return "-"
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if port != "" && !(u.Scheme == "http" && port == "80") && !(u.Scheme == "https" && port == "443") {
		host += ":" + port
	}
	return firstRunes(u.Scheme+"://"+host, 160)
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 32 && c < 127 || c == '\t') {
			return false
		}
	}
	return true
}

type Diff struct {
	BotsBefore, BotsAfter          int
	RemovedBots, AddedBots         []string
	ProjectsBefore, ProjectsAfter  int
	RemovedProjects, AddedProjects []string
}

type keyed struct{ id, name string }

func botKeys(c config.Config) []keyed {
	var out []keyed
	for _, p := range c.Projects {
		for _, b := range p.Bots {
			id := "?" + b.Name
			if b.ID != nil {
				id = *b.ID
			}
			out = append(out, keyed{id, b.Name})
		}
	}
	return dedupSorted(out)
}

func projectKeys(c config.Config) []keyed {
	var out []keyed
	for _, p := range c.Projects {
		id := "?" + p.Path
		if p.ID != nil {
			id = *p.ID
		}
		out = append(out, keyed{id, p.Label})
	}
	return dedupSorted(out)
}

func dedupSorted(in []keyed) []keyed {
	sort.Slice(in, func(i, j int) bool {
		if in[i].id != in[j].id {
			return in[i].id < in[j].id
		}
		return in[i].name < in[j].name
	})
	out := in[:0]
	for i, k := range in {
		if i == 0 || k != in[i-1] {
			out = append(out, k)
		}
	}
	return out
}

func minus(a, b []keyed) []string {
	ids := map[string]bool{}
	for _, k := range b {
		ids[k.id] = true
	}
	out := []string{}
	for _, k := range a {
		if !ids[k.id] {
			out = append(out, k.id+"("+k.name+")")
		}
	}
	return out
}

func ConfigDiff(before, after config.Config) Diff {
	b0, b1 := botKeys(before), botKeys(after)
	p0, p1 := projectKeys(before), projectKeys(after)
	return Diff{
		BotsBefore:      len(b0),
		BotsAfter:       len(b1),
		RemovedBots:     minus(b0, b1),
		AddedBots:       minus(b1, b0),
		ProjectsBefore:  len(p0),
		ProjectsAfter:   len(p1),
		RemovedProjects: minus(p0, p1),
		AddedProjects:   minus(p1, p0),
	}
}
