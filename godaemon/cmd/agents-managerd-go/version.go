package main

import (
	"fmt"
	"io"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/buildid"
)

func versionRequested(args []string) bool {
	return len(args) == 1 && (args[0] == "--version" || args[0] == "-V")
}

func printVersion(w io.Writer) {
	fmt.Fprintln(w, buildid.VersionLine())
}
