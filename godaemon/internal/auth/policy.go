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
	policyManagerAnswer
	policyAnyBot
	policyAgmRole
	policyServiceOnly
	policyUIOnly
	policyAgmGate
)

func (p policy) appliesToChildren() bool {
	return p == policyUserOnly || p == policyUserOrAgm || p == policyUserOrSameProjectBot || p == policyManagerAnswer
}

type routePolicy struct {
	method  string
	pattern string
	policy  policy
}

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

func HasBotVerdict(method, pattern string) bool {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for _, rp := range botRoutePolicies {
		if rp.method == method && rp.pattern == pattern {
			return true
		}
	}
	return false
}

func BotRoutePolicy(method, pattern string) string {
	for _, rp := range botRoutePolicies {
		if rp.method != method || rp.pattern != pattern {
			continue
		}
		switch rp.policy {
		case policyUserOnly:
			return "user_only"
		case policyUserOrAgm:
			return "user_or_agm"
		case policyUserOrSameProjectBot:
			return "user_or_same_project_bot"
		case policyManagerAnswer:
			return "manager_answer"
		case policyAnyBot:
			return "any_bot"
		case policyAgmRole:
			return "agm_role"
		case policyServiceOnly:
			return "service_only"
		case policyUIOnly:
			return "ui_only"
		case policyAgmGate:
		}
	}
	return ""
}

func queryRequiresUser(u *url.URL) bool {
	if u.Path != "/api/quota" && u.Path != "/api/models" {
		return false
	}
	for _, v := range u.Query()["refresh"] {
		switch strings.TrimSpace(v) {
		case "1", "true", "yes":
			return true
		}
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
		seg, ok := decodeSegment(got[i])
		if !ok {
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
