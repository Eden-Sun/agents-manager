package deps

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

type Deps struct {
	DB                    *sql.DB
	LiveStore             *db.CoreStore
	DataDir               string
	OutboxExpiredKeepDays int
	UIToken               auth.Token
	ServiceTokens         map[string]auth.Token
	FleetOperators        func(ctx context.Context) []string
	Upstream              http.Handler
	Gate                  Gate
	Live                  bool
	Refuse                func(method, pattern string) http.Handler
	WSTickets             *wsticket.Store
}

type Access int

const (
	UserOnly Access = iota
	UserAndBot
	SelfAuthenticated
	UserBotAndService
	LiveService Access = 1 << 8
)

var current atomic.Pointer[Deps]

func Configure(d Deps) {
	if d.Upstream != nil {
		if d.Live {
			d.Upstream = liveChildUpstream(d.Upstream)
		} else {
			d.Upstream = ProtectChildRoleReads(d.Upstream)
		}
	}
	current.Store(&d)
}

func Reset() {
	current.Store(nil)
	SetChildAuthenticator(nil)
}

func Current() *Deps {
	return current.Load()
}

func DB() *sql.DB {
	if d := current.Load(); d != nil {
		return d.DB
	}
	return nil
}

func Proxy(w http.ResponseWriter, r *http.Request) {
	d := current.Load()
	if d == nil || d.Upstream == nil {
		http.Error(w, `{"error":"go daemon not initialized"}`, http.StatusServiceUnavailable)
		return
	}
	d.Upstream.ServeHTTP(w, r)
}

func Route(pattern string, a Access, h http.Handler) {
	register(http.MethodGet, pattern, "", false, a, h)
}

func RouteGroup(pattern, group string, a Access, h http.Handler) {
	if group == "" {
		panic("deps: grouped route " + pattern + " needs a P2 group")
	}
	register(http.MethodGet, pattern, group, false, a, h)
}

func RouteWrite(method, pattern, group string, a Access, h http.Handler) {
	if group == "" {
		panic("deps: write route " + pattern + " needs a P2 group")
	}
	register(method, pattern, group, true, a, h)
}

func RouteStream(pattern, group string, h http.Handler) {
	if group == "" {
		panic("deps: grouped route " + pattern + " needs a P2 group")
	}
	recordRoute(http.MethodGet, pattern, group, SelfAuthenticated)
	routes.Register(http.MethodGet, pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := current.Load()
		if d == nil || d.Upstream == nil {
			http.Error(w, `{"error":"unavailable","reason":"not_configured"}`, http.StatusServiceUnavailable)
			return
		}
		if !DatabaseReady(r) {
			d.Upstream.ServeHTTP(w, r)
			return
		}
		if d.Refuse != nil {
			if no := d.Refuse(http.MethodGet, pattern); no != nil {
				no.ServeHTTP(w, r)
				return
			}
		}
		h.ServeHTTP(w, r)
	}))
}

type registeredRoute struct {
	method   string
	pattern  string
	group    string
	access   Access
	declared Access
}

type RouteInfo struct {
	Method, Pattern, Group, Child string
	Access                        Access
}

func RouteTable() []RouteInfo {
	routeMetaMu.RLock()
	defer routeMetaMu.RUnlock()
	out := make([]RouteInfo, 0, len(routeMeta))
	for _, r := range routeMeta {
		out = append(out, RouteInfo{Method: r.method, Pattern: r.pattern, Group: r.group, Access: r.declared, Child: childRuleFor(r.method, r.pattern).String()})
	}
	return out
}

var (
	routeMetaMu   sync.RWMutex
	routeMeta     []registeredRoute
	routeMux      *http.ServeMux
	routePathMux  *http.ServeMux
	routeGroups   map[string]string
	routePathSeen map[string]bool
)

func RegisteredGroups() []string {
	routeMetaMu.RLock()
	defer routeMetaMu.RUnlock()
	var out []string
	for _, r := range routeMeta {
		if r.group != "" && !slices.Contains(out, r.group) {
			out = append(out, r.group)
		}
	}
	slices.Sort(out)
	return out
}

func AccessOf(method, pattern string) (Access, bool) {
	routeMetaMu.RLock()
	defer routeMetaMu.RUnlock()
	for _, r := range routeMeta {
		if r.method == method && r.pattern == pattern {
			return r.access, true
		}
	}
	return 0, false
}

func IsGoOwnedRoute(r *http.Request) (bool, string, string) {
	routeMetaMu.RLock()
	mux := routeMux
	pathMux := routePathMux
	groups := routeGroups
	routeMetaMu.RUnlock()
	if mux == nil {
		return false, "", ""
	}
	if r.Method == http.MethodConnect {
		_, pat := mux.Handler(r)
		if pat == "" || pat == "/" {
			return false, "", ""
		}
		group := groups[pat]
		return true, group, pat
	}
	_, pat := pathMux.Handler(r)
	if pat == "" || pat == "/" {
		return false, "", ""
	}
	method := lookupMethod(r.Method)
	entries := metaForPattern(pat)
	for _, e := range entries {
		if e.method == method {
			return true, e.group, method + " " + pat
		}
	}
	if len(entries) == 0 {
		return false, "", ""
	}
	group := entries[0].group
	for _, e := range entries {
		if e.method == http.MethodGet {
			group = e.group
		}
	}
	return true, group, r.Method + " " + pat
}

func metaForPattern(pattern string) []registeredRoute {
	routeMetaMu.RLock()
	defer routeMetaMu.RUnlock()
	var out []registeredRoute
	for _, e := range routeMeta {
		if e.pattern == pattern {
			out = append(out, e)
		}
	}
	return out
}

func lookupMethod(method string) string {
	if method == http.MethodHead {
		return http.MethodGet
	}
	return method
}

func resolverFor(d Deps, child auth.ChildAuthenticator) auth.Resolver {
	var fleet func(ctx context.Context) []string
	if d.FleetOperators != nil {
		var once sync.Once
		var list []string
		fleet = func(ctx context.Context) []string {
			once.Do(func() { list = d.FleetOperators(ctx) })
			return list
		}
	}
	return auth.Resolver{DB: d.DB, UIToken: d.UIToken, ServiceTokens: d.ServiceTokens, FleetOperators: fleet, Child: child}
}

func PrincipalMayGet(ctx context.Context, p auth.Principal, path string) (bool, error) {
	d := current.Load()
	if d == nil {
		return false, nil
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return false, err
	}
	rej := resolverFor(*d, wiredChildAuth()).Check(p, r)
	if rej != nil && rej.Status >= http.StatusInternalServerError {
		return false, errors.New("authorization unavailable")
	}
	return rej == nil, nil
}

func recordRoute(method, pattern, group string, declared Access) {
	routeMetaMu.Lock()
	full := method + " " + pattern
	routeMeta = append(routeMeta, registeredRoute{method: method, pattern: pattern, group: group, access: declared &^ LiveService, declared: declared})
	if routeMux == nil {
		routeMux = http.NewServeMux()
		routePathMux = http.NewServeMux()
		routeGroups = make(map[string]string)
		routePathSeen = make(map[string]bool)
	}
	routeMux.HandleFunc(full, func(http.ResponseWriter, *http.Request) {})
	routeGroups[full] = group
	if !routePathSeen[pattern] {
		routePathSeen[pattern] = true
		routePathMux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	}
	routeMetaMu.Unlock()
}

func register(method, pattern, group string, write bool, access Access, h http.Handler) {
	a := access &^ LiveService
	recordRoute(method, pattern, group, access)

	rule := childRuleFor(method, pattern)
	botVerdict := auth.HasBotVerdict(method, pattern)
	routes.Register(method, pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := current.Load()
		if d == nil || d.Upstream == nil {
			http.Error(w, `{"error":"unavailable","reason":"not_configured"}`, http.StatusServiceUnavailable)
			return
		}
		child := wiredChildAuth()
		if rule == childRoleRequired && auth.CarriesChildCredentials(r.Header) {
			refuseChildWithoutRole(w, r, d, child)
			return
		}
		rule := rule
		if d.Live && auth.CarriesChildCredentials(r.Header) {
			if !liveChildOpen(method, pattern, rule) {
				d.Upstream.ServeHTTP(w, r)
				return
			}
			rule = childServed
		}
		if forwardToRust(r, child != nil && rule != childToRust) {
			d.Upstream.ServeHTTP(w, r)
			return
		}
		serve := func(d Deps) {
			h := h
			if d.Refuse != nil {
				if no := d.Refuse(method, pattern); no != nil {
					h = no
				}
			}
			if a == SelfAuthenticated {
				h.ServeHTTP(w, r)
				return
			}
			auth.Middleware(resolverFor(d, child))(gate(access, rule, d.Live, botVerdict, h)).ServeHTTP(w, r)
		}
		whileReadable(d, w, r, func(d Deps) {
			if !write {
				serve(d)
			} else {
				whileReadable(&d, w, r, serve)
			}
		})
	}))
}

func gate(a Access, child childRule, live, botVerdict bool, h http.Handler) http.Handler {
	kinds := []auth.Kind{auth.User}
	if live && a&LiveService != 0 {
		kinds = append(kinds, auth.Service)
	}
	switch a &^ LiveService {
	case UserAndBot:
		if botVerdict {
			kinds = append(kinds, auth.Bot)
		}
	case UserBotAndService:
		kinds = append(kinds, auth.Service)
		if botVerdict {
			kinds = append(kinds, auth.Bot)
		}
	case UserOnly, SelfAuthenticated, LiveService:
	}
	if child == childServed {
		kinds = append(kinds, auth.Child)
	}
	return auth.Require(kinds...)(h)
}

func forwardToRust(r *http.Request, childHere bool) bool {
	return auth.CarriesChildCredentials(r.Header) && !childHere
}
