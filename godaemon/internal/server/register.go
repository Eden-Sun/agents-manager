package server

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func init() {
	routes.Register(http.MethodGet, "/healthz", http.HandlerFunc(healthz))
}
