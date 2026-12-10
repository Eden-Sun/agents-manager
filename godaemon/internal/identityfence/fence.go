package identityfence

import (
	"strings"
	"sync"
)

const localHost = "local"

type key struct{ host, kind, identity string }

var (
	mu     sync.Mutex
	fences = map[key]*sync.RWMutex{}
)

func lockFor(host, kind, identity string) *sync.RWMutex {
	host = strings.TrimSpace(host)
	if host == "" {
		host = localHost
	}
	k := key{host, kind, strings.TrimSpace(identity)}
	mu.Lock()
	defer mu.Unlock()
	l, ok := fences[k]
	if !ok {
		l = &sync.RWMutex{}
		fences[k] = l
	}
	return l
}

func Admit(host, kind string, identity *string) func() {
	if identity == nil || strings.TrimSpace(*identity) == "" {
		return nil
	}
	l := lockFor(host, kind, *identity)
	l.RLock()
	var once sync.Once
	return func() { once.Do(l.RUnlock) }
}

func Exclusive(host, kind, identity string) func() {
	l := lockFor(host, kind, identity)
	l.Lock()
	var once sync.Once
	return func() { once.Do(l.Unlock) }
}
