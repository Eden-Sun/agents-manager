package main

import (
	"fmt"
	"io"
	"runtime/debug"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
)

const daemonVersion = "0.3.3"

func versionLine() string {
	sha, dirty := "unknown", ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				sha = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					dirty = "-dirty"
				}
			}
		}
	}
	return "agents-managerd " + daemonVersion + " " + sha + dirty
}

func stripServe(args []string) []string {
	if len(args) > 0 && args[0] == "serve" {
		return args[1:]
	}
	return args
}

func builtinCommand(args []string, stdout, stderr io.Writer) (int, bool) {
	switch args[0] {
	case "--version", "-V":
		fmt.Fprintln(stdout, versionLine())
		return 0, true
	case "--help", "-h":
		io.WriteString(stdout, topLevelHelp)
		return 0, true
	case "help":
		if len(args) == 1 {
			io.WriteString(stdout, topLevelHelp)
			return 0, true
		}
		if sub, ok := cli.Lookup(args[1]); ok {
			return sub([]string{"--help"}, nil, stdout, stderr), true
		}
		fmt.Fprintf(stderr, unknownSubcommandFormat, args[1])
		return 2, true
	}
	if strings.HasPrefix(args[0], "-") {
		return 0, false
	}
	if _, ok := cli.Lookup(args[0]); ok {
		return 0, false
	}
	fmt.Fprintf(stderr, unknownSubcommandFormat, args[0])
	return 2, true
}
