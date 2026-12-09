package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type Site struct {
	Host  ports.HostID
	Fence ports.HostFence
	Files ports.LocalFS
	Exec  ports.HostExecPort
}

func (s Site) IsLocal() bool { return s.Host == hostexec.LocalHost }

func (s Site) script(ctx context.Context, script string) (string, error) {
	res, err := s.Exec.Exec(ctx, s.Fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.StdoutTruncated {
		return "", fmt.Errorf("transcript output on %s was truncated", s.Host)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("transcript read on %s exited %d: %s", s.Host, res.ExitCode, res.Stderr)
	}
	return res.Stdout, nil
}

func (s Site) ReadSmall(ctx context.Context, path string, max int64) (string, error) {
	if s.IsLocal() {
		b, err := s.Files.ReadFile(ctx, path, max)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return s.script(ctx, fmt.Sprintf("head -c %d -- %s 2>/dev/null; :", max, hosts.SHQuote(path)))
}

func (s Site) Tail(ctx context.Context, path string, max int64) (string, bool) {
	if s.IsLocal() {
		return transcriptread.ReadTail(ctx, s.Files, path, max)
	}
	f := hosts.SHQuote(path)
	out, err := s.script(ctx, fmt.Sprintf("if [ -f %s ] && [ ! -L %s ] && [ -n \"$(find %s -maxdepth 0 -type f -links 1 2>/dev/null)\" ]; then tail -c %d %s; fi; :", f, f, f, max, f))
	if err != nil || out == "" {
		return "", false
	}
	return out, true
}

func (s Site) Shell(ctx context.Context, script string) (string, error) {
	return s.script(ctx, script)
}

func asU64(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 64)
	return u, err == nil
}

func asI64(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil
}
