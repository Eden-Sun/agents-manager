package auth

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
			ctx := context.WithValue(r.Context(), principalKey{}, p)
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
				var bot, service *string
				switch p.Kind {
				case Bot:
					if p.BotID != "" && rv.DB != nil {
						var name string
						if err := rv.DB.QueryRowContext(ctx, "SELECT name FROM bots WHERE id = ? AND deleted_at IS NULL", p.BotID).Scan(db.StrictDests(&name)...); err == nil {
							label := fmt.Sprintf("%s(%s)", p.BotID, name)
							bot = &label
						}
					}
				case Child:
					if p.ChildID != "" {
						bot = &p.ChildID
					}
				case Service:
					if p.ServiceID != "" {
						service = &p.ServiceID
					}
				case Unauthenticated, User:
				}
				ctx = configcheck.WithHTTPCaller(ctx, configcheck.DescribeRequest(r, bot, service))
			}
			next.ServeHTTP(w, r.WithContext(ctx))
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
