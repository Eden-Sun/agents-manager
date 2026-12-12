package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type relocateProbe struct{ c *core }

func (p relocateProbe) ProbeRemoteDir(ctx context.Context, host, path string) (bool, string, error) {
	script := fmt.Sprintf("if [ -d %s ]; then printf 'AM_DIR=1\\n'; else printf 'AM_DIR=0\\n'; fi; printf 'AM_HOME=%%s\\n' \"$HOME\"", hosts.SHQuote(path))
	out, known, err := p.c.remoteShell(ctx, host, script)
	if err != nil {
		return false, "", err
	}
	if !known {
		return false, "", errors.New("remote directory probe: no fence for host " + host)
	}
	dir, home := "", ""
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "AM_DIR="); ok {
			dir = v
		}
		if v, ok := strings.CutPrefix(line, "AM_HOME="); ok {
			home = v
		}
	}
	if dir != "0" && dir != "1" {
		return false, "", errors.New("remote directory probe gave no answer")
	}
	return dir == "1", home, nil
}
