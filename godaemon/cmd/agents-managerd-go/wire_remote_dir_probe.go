package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type remoteDirProber struct{ c *core }

func (p remoteDirProber) ProbeRemoteDir(ctx context.Context, host, path string) (bool, string, error) {
	if p.c.rt.Mode != ports.ModeLive {
		return false, "", &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "unavailable", "reason": "not_live", "what": "remote_probe"}}
	}
	conn, ok := p.c.share.conns.HostConn(ctx, host)
	if !ok || !conn.IsConnected() {
		return false, "", &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "unavailable", "reason": "host_unreachable", "what": "remote_probe"}}
	}
	script := fmt.Sprintf("if [ -d %s ]; then printf 'AM_DIR=1\\n'; else printf 'AM_DIR=0\\n'; fi; printf 'AM_HOME=%%s\\n' \"$HOME\"", herdr.ShQuote(path))
	out, err := conn.ExecTimeout(ctx, script, admin.TimeoutQuick)
	if err != nil {
		return false, "", &ports.LcError{Kind: ports.LcUpstream, Body: map[string]any{"error": "upstream", "reason": "remote_probe_failed"}}
	}
	field := func(key string) (string, bool) {
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(line, key); ok {
				return v, true
			}
		}
		return "", false
	}
	dir, ok := field("AM_DIR=")
	if !ok || (dir != "0" && dir != "1") {
		return false, "", &ports.LcError{Kind: ports.LcUpstream, Body: map[string]any{"error": "upstream", "reason": "remote_directory_probe_no_answer"}}
	}
	home, _ := field("AM_HOME=")
	if home == "" {
		home, _ = conn.Home(ctx)
	}
	return dir == "1", strings.TrimRight(home, "/"), nil
}
