package auth

import (
	"context"
	"net/http"
)

type principalKey struct{}

func Middleware(rv Resolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, rej := rv.Authorize(r)
			if rej != nil {
				writeRejection(w, rej)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
		})
	}
}

func Require(kinds ...Kind) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				writeRejection(w, unauthorized())
				return
			}
			for _, k := range kinds {
				if p.Kind == k {
					next.ServeHTTP(w, r)
					return
				}
			}
			writeRejection(w, &Rejection{Status: http.StatusForbidden, Body: bodyUserOnly})
		})
	}
}

func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

func WriteRejection(w http.ResponseWriter, rej *Rejection) {
	writeRejection(w, rej)
}

func writeRejection(w http.ResponseWriter, rej *Rejection) {
	if rej.Body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(rej.Status)
	if rej.Body != "" {
		_, _ = w.Write([]byte(rej.Body))
	}
}
