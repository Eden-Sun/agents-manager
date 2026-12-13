package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	unhandledLogEvery = time.Minute
	unhandledLogKeys  = 512
)

type unhandledInGo struct {
	mu   sync.Mutex
	seen map[string]unhandledSeen
	now  func() time.Time
	warn func(method, path string, suppressed int)
}

type unhandledSeen struct {
	at         time.Time
	suppressed int
}

func newUnhandledInGo() *unhandledInGo {
	return &unhandledInGo{
		seen: map[string]unhandledSeen{},
		now:  time.Now,
		warn: func(method, path string, suppressed int) {
			slog.Warn("live: request reached no Go handler, answered 502", "method", method, "path", path, "suppressed", suppressed)
		},
	}
}

func (u *unhandledInGo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if suppressed, ok := u.shouldLog(r.Method + " " + path); ok {
		u.warn(r.Method, path, suppressed)
	}
	body, _ := json.Marshal(struct {
		Error  string `json:"error"`
		Method string `json:"method"`
		Path   string `json:"path"`
	}{"not_handled_in_go", r.Method, path})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write(body)
}

func (u *unhandledInGo) shouldLog(key string) (int, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	if s, ok := u.seen[key]; ok && now.Sub(s.at) < unhandledLogEvery {
		s.suppressed++
		u.seen[key] = s
		return 0, false
	}
	prev := u.seen[key].suppressed
	if len(u.seen) >= unhandledLogKeys {
		for k, s := range u.seen {
			if now.Sub(s.at) >= unhandledLogEvery {
				delete(u.seen, k)
			}
		}
		if len(u.seen) >= unhandledLogKeys {
			clear(u.seen)
		}
	}
	u.seen[key] = unhandledSeen{at: now}
	return prev, true
}
