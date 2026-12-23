package auth

import (
	"context"
	"net/http"
)

const (
	bodyChildNotRegistered = `{"error":"child_not_registered"}`
	bodyChildScope         = `{"error":"child_scope_denied"}`
	childPaneAuthorizePath = "/api/pane-authorize"
)

type ChildAuthenticator interface {
	ChildAuthWired() bool
	AuthenticateChild(ctx context.Context, spawnID, token string) (childID, parentBotID string, status int)
}

func (p Principal) CallerBot() (string, bool) {
	switch p.Kind {
	case Bot:
		return p.BotID, p.BotID != ""
	case Child:
		return p.ChildID, p.ChildID != ""
	case Unauthenticated, User, Service:
	}
	return "", false
}

func (rv Resolver) resolveChild(r *http.Request, mixed bool) (Principal, *Rejection) {
	if mixed {
		return Principal{}, unauthorized()
	}
	if rv.Child == nil {
		return Principal{}, unavailable()
	}
	childID, parentID, status := rv.Child.AuthenticateChild(r.Context(), headerVisible(r.Header, headerChildSpawn), headerVisible(r.Header, headerChildToken))
	switch {
	case status == http.StatusConflict:
		return Principal{}, &Rejection{Status: status, Body: bodyChildNotRegistered}
	case status != 0:
		return Principal{}, &Rejection{Status: status}
	case childID == "" || parentID == "":
		return Principal{}, unavailable()
	}
	if !childMethodAllowed(r.Method, r.URL.EscapedPath(), parentID) {
		return Principal{}, &Rejection{Status: http.StatusForbidden, Body: bodyChildScope}
	}
	return Principal{Kind: Child, ChildID: childID, ParentBotID: parentID}, nil
}

func childMethodAllowed(method, escaped, parentID string) bool {
	if isGetOrHead(method) {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	if escaped == childPaneAuthorizePath {
		return true
	}
	segs, ok := decodedSegments(escaped)
	return ok && len(segs) == 4 && segs[0] == "api" && segs[1] == "bots" && segs[2] == parentID && segs[3] == "prompt"
}

func (rv Resolver) childCheck(p Principal, r *http.Request) *Rejection {
	escaped := r.URL.EscapedPath()
	segs, decodeOK := decodedSegments(escaped)
	scheduleRead := false
	if pol, ok := policyFor(r.Method, r.URL); ok && pol.appliesToChildren() {
		if pol != policyUserOrSameProjectBot {
			return userOnly()
		}
		if decodeOK {
			allowed, err := rv.scheduleReadAllows(r.Context(), p.ParentBotID, false, segs)
			if err != nil {
				return unavailable()
			}
			scheduleRead = allowed
		}
		if !scheduleRead {
			return userOnly()
		}
	}
	if !decodeOK {
		return botScopeDenied(p.ChildID, "")
	}
	if !scheduleRead {
		rej, err := rv.authorizeBotPath(r.Context(), p.ChildID, r.Method, segs)
		if err != nil {
			return unavailable()
		}
		if rej != nil {
			return rej
		}
	}
	if rej := rv.shareGuard(r.Method, segs); rej != nil {
		return rej
	}
	if isGetOrHead(r.Method) && handlerUserOnly(escaped) {
		return userOnly()
	}
	return nil
}
