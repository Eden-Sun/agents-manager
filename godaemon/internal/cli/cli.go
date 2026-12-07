package cli

import (
	"fmt"
	"io"
	"sync"
)

type RunFunc func(args []string, stdin io.Reader, stdout, stderr io.Writer) int

var (
	mu       sync.Mutex
	commands = map[string]RunFunc{}
)

func Register(name string, run RunFunc) {
	mu.Lock()
	defer mu.Unlock()
	if _, ok := commands[name]; ok {
		panic(fmt.Sprintf("cli: subcommand %q registered twice", name))
	}
	commands[name] = run
}

func Lookup(name string) (RunFunc, bool) {
	mu.Lock()
	defer mu.Unlock()
	run, ok := commands[name]
	return run, ok
}
