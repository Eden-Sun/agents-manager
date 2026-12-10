package cclass

import (
	"context"
	"net/http"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ShellIdentityDeleter interface {
	Delete(ctx context.Context, host, identity string) (map[string]any, error)
}

func init() {
	routeWrite(http.MethodDelete, "/api/hosts/{name}/shell-identities/{identity}", deps.UserOnly, deleteShellIdentity)
}

var shellIdentityNames = map[string]bool{"cc0": true, "cc1": true, "cc2": true, "cc3": true, "cc4": true, "cc5": true, "cc6": true}

func validSlugName(name string) bool {
	if name == "" || len(name) > 32 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

var shellHostLocks = struct {
	sync.Mutex
	m map[string]chan struct{}
}{m: map[string]chan struct{}{}}

func lockShellHost(ctx context.Context, host string) (func(), error) {
	shellHostLocks.Lock()
	ch, ok := shellHostLocks.m[host]
	if !ok {
		ch = make(chan struct{}, 1)
		shellHostLocks.m[host] = ch
	}
	shellHostLocks.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func deleteShellIdentity(ctx context.Context, q request) (any, error) {
	host, identity := q.PathValue("name"), q.PathValue("identity")
	if q.principal.Kind != auth.User {
		return nil, forbidden(map[string]any{"error": "forbidden", "reason": "user_only", "host": host, "kind": "claude", "identity": identity})
	}
	kind, ok := lastQuery(q.Request, "kind")
	if !ok || kind != "claude" || !validSlugName(host) || !shellIdentityNames[identity] {
		return nil, badValue(map[string]any{
			"error": "bad_request", "reason": "invalid_shell_identity",
			"message": "Shell identity deletion requires kind=claude and a valid host cc0..cc6.",
			"host":    host, "kind": "claude", "identity": identity,
		})
	}
	if q.rt.ShellIDs == nil {
		return nil, notWired("shell_identity_delete")
	}
	unlock, err := lockShellHost(ctx, host)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
			"error": "unavailable", "reason": "canceled", "host": host, "kind": "claude", "identity": identity,
		}}
	}
	defer unlock()
	return q.rt.ShellIDs.Delete(ctx, host, identity)
}
