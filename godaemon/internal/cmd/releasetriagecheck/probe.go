package releasetriagecheck

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const probeTimeout = 20 * time.Second

var errProbeTimeout = errors.New("timed out")

type Runner interface {
	Sh(script string, timeout time.Duration) (string, error)
}

type osRunner struct{}

func (osRunner) Sh(script string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", errProbeTimeout
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return "", err
	}
	return string(out), nil
}

func loginAbsSh(name string) string {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			name = ""
			break
		}
	}
	return fmt.Sprintf(`p=$( "${SHELL:-/bin/sh}" -lic "command -v %[1]s" 2>/dev/null | tail -1 ); case "$p" in /*) ;; *) p="" ;; esac; [ -n "$p" ] || p=$(command -v "%[1]s" 2>/dev/null); case "$p" in /*) ;; *) p="" ;; esac`, name)
}

func installedVersion(r Runner, kind string) (string, error) {
	script := strings.TrimRight(loginAbsSh(kind), " \t\r\n") + `; printf 'AM_VER=%s\n' "$([ -n "$p" ] && "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r')"`
	out, err := r.Sh(script, probeTimeout)
	if err != nil {
		if errors.Is(err, errProbeTimeout) {
			return "", fmt.Errorf("`%s --version` timed out", kind)
		}
		return "", err
	}
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if _, v, ok := strings.Cut(l, "AM_VER="); ok {
			line = strings.TrimSpace(v)
			break
		}
	}
	v, ok := cliVersionString(line)
	if !ok {
		return "", fmt.Errorf("`%s --version` 回了「%s」，看不出版本", kind, strings.TrimSpace(out))
	}
	return v, nil
}
