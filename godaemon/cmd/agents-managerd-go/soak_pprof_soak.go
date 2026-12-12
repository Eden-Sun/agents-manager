//go:build soak

package main

import (
	"net/http"
	_ "net/http/pprof"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

func init() {
	if addr := os.Getenv("AGM_SOAK_PPROF"); addr != "" {
		go func() {
			defer gosafe.Recover("soak.pprof")
			_ = http.ListenAndServe(addr, nil)
		}()
	}
}
