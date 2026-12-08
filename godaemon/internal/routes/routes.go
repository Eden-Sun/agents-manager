package routes

import (
	"fmt"
	"net/http"
	"sync"
)

type route struct {
	pattern string
	handler http.Handler
}

var (
	mu       sync.Mutex
	registry []route
)

func Register(method, pattern string, h http.Handler) {
	mu.Lock()
	defer mu.Unlock()
	full := method + " " + pattern
	for _, r := range registry {
		if r.pattern == full {
			panic(fmt.Sprintf("routes: %q registered twice", full))
		}
	}
	registry = append(registry, route{pattern: full, handler: h})
}

func Handler(fallback http.Handler) http.Handler {
	mu.Lock()
	defer mu.Unlock()
	mux := http.NewServeMux()
	for _, r := range registry {
		mux.Handle(r.pattern, r.handler)
	}
	mux.Handle("/", fallback)
	return mux
}

func Patterns() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, 0, len(registry))
	for _, r := range registry {
		out = append(out, r.pattern)
	}
	return out
}
