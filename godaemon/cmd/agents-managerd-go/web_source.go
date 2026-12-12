package main

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const (
	webEmbedded = "embedded"
	webUpstream = "upstream"
)

func checkWebSource(source, shadowDB string) error {
	switch {
	case source != webEmbedded && source != webUpstream:
		return fmt.Errorf("--web must be %s or %s, got %q", webEmbedded, webUpstream, source)
	case source == webUpstream && shadowDB != "":
		return errors.New("--web upstream cannot be used with --shadow-db: the shadow has no upstream")
	}
	return nil
}

func ownWeb(source string) func(*http.Request) bool {
	if source == webUpstream {
		return func(*http.Request) bool { return false }
	}
	return deps.DatabaseReady
}
