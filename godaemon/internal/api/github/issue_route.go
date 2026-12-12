package github

import (
	"fmt"
	"net/http"
	"strconv"

	gh "github.com/Eden-Sun/agents-manager/godaemon/internal/github"
)

func issueRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.PathValue("number")
		if _, err := strconv.ParseUint(raw, 10, 64); err != nil {
			writeError(w, &gh.Error{Kind: gh.ErrBad, Msg: fmt.Sprintf("Invalid URL: Cannot parse value at index 1 with value `%s` to a `u64`", raw)})
			return
		}
		next.ServeHTTP(w, r)
	})
}
