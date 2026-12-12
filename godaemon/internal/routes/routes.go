package routes

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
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

type MethodMismatchHook func(w http.ResponseWriter, r *http.Request, pattern string, methods []string) bool

var mismatchHook MethodMismatchHook

func SetMethodMismatchHook(h MethodMismatchHook) {
	mu.Lock()
	defer mu.Unlock()
	mismatchHook = h
}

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
	paths := http.NewServeMux()
	registered := map[string]bool{}
	methods := map[string][]string{}
	for _, r := range registry {
		mux.Handle(r.pattern, r.handler)
		registered[r.pattern] = true
		method, pattern, _ := strings.Cut(r.pattern, " ")
		if _, seen := methods[pattern]; !seen {
			paths.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
		}
		if !slices.Contains(methods[pattern], method) {
			methods[pattern] = append(methods[pattern], method)
		}
	}
	mux.Handle("/", fallback)
	hook := mismatchHook
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			if _, pat := paths.Handler(r); pat != "" {
				method := r.Method
				if method == http.MethodHead {
					method = http.MethodGet
				}
				if !registered[method+" "+pat] {
					if hook != nil && hook(w, r, pat, methods[pat]) {
						return
					}
					fallback.ServeHTTP(w, r)
					return
				}
			}
		}
		mux.ServeHTTP(w, r)
	})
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
