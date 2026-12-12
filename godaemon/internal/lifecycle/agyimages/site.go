package agyimages

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	listTimeout  = 10 * time.Second
	fetchTimeout = 120 * time.Second
	tailTimeout  = 30 * time.Second
	outputLimit  = int64(4) << 30
)

type site struct {
	s        *Service
	host     string
	fence    ports.HostFence
	prefix   string
	home     string
	recorded string
}

func (t site) local() bool { return t.host == hostexec.LocalHost }

func (s *Service) identityHome(ctx context.Context, host string, identity *string) (string, bool) {
	if identity == nil {
		return "", false
	}
	name := strings.TrimSpace(*identity)
	if name == "" {
		return "", false
	}
	id, err := s.d.Identities.ForHost(ctx, host, name)
	if err != nil || id == nil || id.Kind != "agy" {
		return "", false
	}
	return tools.AgyIdentityHome(id.Env)
}

func (s *Service) site(ctx context.Context, host string, identity, recorded *string) (site, bool) {
	own, hasOwn := s.identityHome(ctx, host, identity)
	effective := func(base string) string {
		if hasOwn {
			return config.ExpandHome(own, base)
		}
		return base
	}
	t := site{s: s, host: host}
	if t.local() {
		home := s.d.Identities.LocalHome()
		if home == "" {
			return site{}, false
		}
		t.home = effective(home)
		if recorded != nil && strings.HasPrefix(*recorded, "/") {
			if fi, err := s.d.Files.Stat(ctx, *recorded); err == nil && fi.Mode().IsRegular() {
				t.recorded = *recorded
			}
		}
		return t, true
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil || !s.d.Hosts.Connected(ctx, *fence) {
		return site{}, false
	}
	home, err := s.d.Hosts.Home(ctx, *fence)
	if err != nil {
		slog.Debug("agy transcript: remote home unknown", "host", host, "error", err)
		return site{}, false
	}
	t.fence, t.home = *fence, effective(home)
	t.prefix = hosts.RemotePathPrefix(s.d.Hosts.RemotePath(ctx, *fence))
	return t, true
}

func (t site) exec(ctx context.Context, script string, timeout time.Duration) (string, error) {
	ctx = ports.WithExecOutputLimit(ports.WithExecBudget(ctx, timeout), outputLimit)
	res, err := t.s.d.Exec.Exec(ctx, t.fence, t.prefix+script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		if stderr == "" {
			stderr = "no stderr"
		}
		return "", fmt.Errorf("ssh %s failed (exit status: %d): %s", t.host, res.ExitCode, stderr)
	}
	if res.StdoutTruncated {
		return "", fmt.Errorf("agy images output on `%s` was truncated", t.host)
	}
	return res.Stdout, nil
}

func (t site) brainRoot(id string) string {
	return path.Join(t.home, ".gemini", "antigravity-cli", "brain", id)
}

func (t site) brainList(ctx context.Context, id string) (Snapshot, bool) {
	if !transcript.AgyValidSessionID(id) {
		return nil, false
	}
	if t.local() {
		snap, err := TakeSnapshot(t.brainRoot(id))
		return snap, err == nil
	}
	out, err := t.exec(ctx, RemoteListScript(t.brainRoot(id)), listTimeout)
	if err != nil {
		return nil, false
	}
	return ParseListing(out), true
}

func (t site) prefetch(ctx context.Context, id string, rels []string) (Prefetched, error) {
	if !transcript.AgyValidSessionID(id) {
		return Prefetched{}, errors.New("invalid conversation id")
	}
	out, err := t.exec(ctx, RemoteFetchScript(t.brainRoot(id), rels), fetchTimeout)
	if err != nil {
		return Prefetched{}, err
	}
	return ParseFetch(out, rels), nil
}

func (t site) transcript(ctx context.Context, id string) (string, bool) {
	if !transcript.AgyValidSessionID(id) {
		return "", false
	}
	file := transcript.AgyPathOf(t.home, t.recorded, id, t.local())
	if t.local() {
		return transcriptread.ReadTail(ctx, t.s.d.Files, file, transcript.MaxReadBytes)
	}
	f := hosts.SHQuote(file)
	out, err := t.exec(ctx, fmt.Sprintf("if [ -f %s ] && [ ! -L %s ]; then tail -c %d %s; fi; :", f, f, transcript.MaxReadBytes, f), tailTimeout)
	if err != nil {
		slog.Debug("agy transcript: remote transcript unreadable", "host", t.host, "error", err)
		return "", false
	}
	return out, out != ""
}
