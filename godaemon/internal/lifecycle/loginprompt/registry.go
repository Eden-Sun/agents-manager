package loginprompt

import (
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const ViaTurn = "turn_auth_failure"

type Needed struct {
	Since string `json:"since"`
	Via   string `json:"via"`
}

type key struct{ host, identity string }

type Registry struct {
	mu  sync.Mutex
	m   map[key]Needed
	now func() string
}

func NewRegistry() *Registry {
	return &Registry{m: map[key]Needed{}, now: db.Now}
}

func (r *Registry) Mark(host, identity, via string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key{host, identity}
	if _, ok := r.m[k]; ok {
		return false
	}
	r.m[k] = Needed{Since: r.now(), Via: via}
	return true
}

func (r *Registry) Clear(host, identity string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key{host, identity}
	_, ok := r.m[k]
	delete(r.m, k)
	return ok
}

func (r *Registry) ForgetHost(host string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	before := len(r.m)
	for k := range r.m {
		if k.host == host {
			delete(r.m, k)
		}
	}
	return len(r.m) != before
}

func (r *Registry) Get(host, identity string) (Needed, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, ok := r.m[key{host, identity}]
	return n, ok
}

func (r *Registry) Empty() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.m) == 0
}

func (r *Registry) Decorate(host string, identities map[string]any) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, entry := range identities {
		obj, isObj := entry.(map[string]any)
		n, marked := r.m[key{host, name}]
		if isObj && marked {
			obj["login_needed"] = map[string]any{"since": n.Since, "via": n.Via}
		}
	}
	return identities
}
