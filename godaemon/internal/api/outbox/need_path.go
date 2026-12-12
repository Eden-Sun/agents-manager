package outbox

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func needPath(h func(http.ResponseWriter, *http.Request) bool) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !deps.Current().Live {
			return h(w, r)
		}
		for _, pair := range axumjson.ParsePairs(r.URL.RawQuery) {
			if pair[0] == "path" {
				return h(w, r)
			}
		}
		apierr.JSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": "path required"})
		return true
	}
}
