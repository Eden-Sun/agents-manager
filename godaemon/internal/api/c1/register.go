package c1

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func init() {
	deps.Route("/api/release-triage", deps.UserAndBot, http.HandlerFunc(getReleaseTriage))
	deps.Route("/api/messages/{id}/translate-record", deps.UserOnly, http.HandlerFunc(getTranslateRecord))
	deps.Route("/api/translate-records", deps.UserOnly, http.HandlerFunc(listTranslateRecords))
}
