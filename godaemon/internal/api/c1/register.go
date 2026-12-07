package c1

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/env"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func init() {
	routes.Register(http.MethodGet, "/api/release-triage", env.Secure(auth.User, auth.Bot)(http.HandlerFunc(getReleaseTriage)))
	routes.Register(http.MethodGet, "/api/messages/{id}/translate-record", env.Secure(auth.User)(http.HandlerFunc(getTranslateRecord)))
	routes.Register(http.MethodGet, "/api/translate-records", env.Secure(auth.User)(http.HandlerFunc(listTranslateRecords)))
}
