package env

import (
	"database/sql"
	"net/http"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

type State struct {
	DB       *sql.DB
	DataDir  string
	UIToken  string
	Upstream http.Handler
}

var (
	mu  sync.RWMutex
	cur *State
)

func Init(s State) {
	mu.Lock()
	defer mu.Unlock()
	cur = &s
}

func Current() *State {
	mu.RLock()
	defer mu.RUnlock()
	return cur
}

func Secure(kinds ...auth.Kind) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		guarded := auth.Require(kinds...)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s := Current()
			if s == nil || s.DB == nil {
				Proxy(w, r)
				return
			}
			auth.Middleware(auth.Resolver{DB: s.DB, UIToken: s.UIToken})(guarded).ServeHTTP(w, r)
		})
	}
}

func Proxy(w http.ResponseWriter, r *http.Request) {
	s := Current()
	if s == nil || s.Upstream == nil {
		http.Error(w, `{"error":"go daemon not initialized"}`, http.StatusServiceUnavailable)
		return
	}
	s.Upstream.ServeHTTP(w, r)
}
