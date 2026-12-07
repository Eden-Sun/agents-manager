package auth

import (
	"net/http"
	"net/url"
	"strings"
)

type policy int

const (
	policyUserOnly policy = iota + 1
	policyUserOrAgm
	policyUserOrSameProjectBot
)

type routePolicy struct {
	method  string
	pattern string
	policy  policy
}

const bodyUserOnly = `{"error":"forbidden","reason":"user_only"}`

func policyFor(method string, u *url.URL) (policy, bool) {
	if method == http.MethodGet || method == http.MethodHead {
		if queryRequiresUser(u) {
			return policyUserOrAgm, true
		}
	}
	m := method
	if m == http.MethodHead {
		m = http.MethodGet
	}
	for _, rp := range botRoutePolicies {
		if rp.method == m && patternMatches(rp.pattern, u.EscapedPath()) {
			return rp.policy, true
		}
	}
	return 0, false
}

func queryRequiresUser(u *url.URL) bool {
	if u.Path != "/api/quota" && u.Path != "/api/models" {
		return false
	}
	switch strings.TrimSpace(u.Query().Get("refresh")) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func patternMatches(pattern, escaped string) bool {
	want := strings.Split(pattern, "/")
	got := strings.Split(escaped, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		seg, err := url.PathUnescape(got[i])
		if err != nil {
			return false
		}
		isParam := strings.HasPrefix(want[i], "{") && strings.HasSuffix(want[i], "}")
		if isParam && seg != "" {
			continue
		}
		if want[i] != seg {
			return false
		}
	}
	return true
}

func denyBot(p Principal, method string, u *url.URL) *Rejection {
	if p.Kind != Bot {
		return nil
	}
	if _, ok := policyFor(method, u); ok {
		return &Rejection{Status: http.StatusForbidden, Body: bodyUserOnly}
	}
	return nil
}
