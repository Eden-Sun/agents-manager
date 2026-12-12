package server

import (
	"net/http"
	"strings"
)

const apiRouteNotFoundBody = `{"error":"not_found","what":"route"}`

const APIRouteNotFoundBody = apiRouteNotFoundBody

func APIRouteNotFound(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.EscapedPath(); p != "/api" && !strings.HasPrefix(p, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(apiRouteNotFoundBody))
	})
}
