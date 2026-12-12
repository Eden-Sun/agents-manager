package trust

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const remoteRaceAttempts = 2

const remoteResolveSymlink = `while [ -L "$F" ]; do
  _R=$(readlink -f -- "$F" 2>/dev/null || realpath -- "$F" 2>/dev/null || true)
  if [ -n "$_R" ]; then F="$_R"; break; fi
  _T=$(readlink -- "$F" 2>/dev/null || true)
  _P=""
  case "$_T" in
    /*) _P="$_T" ;;
    ?*) _D=$(cd -P -- "$(dirname -- "$F")" 2>/dev/null && cd -P -- "$(dirname -- "$_T")" 2>/dev/null && pwd -P)
        [ -n "$_D" ] && _P="$_D/$(basename -- "$_T")" ;;
  esac
  [ -n "$_P" ] && [ "$_P" != "$F" ] || break
  F="$_P"
done
`

func remoteWriteScript(storeQ, sumQ, body string) string {
	delim := "AM_TRUST_EOF"
	for strings.Contains(body, delim) {
		delim += "_"
	}
	return "set -e\numask 077\nF=" + storeQ + "\n" + remoteResolveSymlink +
		"D=$(dirname \"$F\")\nmkdir -p \"$D\"\ncur=missing\nif [ -f \"$F\" ]; then cur=$(cksum < \"$F\"); fi\n" +
		"if [ \"$cur\" != " + sumQ + " ]; then printf 'AM_TRUST_CHANGED\\n'; exit 0; fi\n" +
		"T=\"$D/.$(basename \"$F\").am-trust.$$.tmp\"\ntrap 'rm -f \"$T\"' EXIT\ncat > \"$T\" <<'" + delim + "'\n" + body + "\n" + delim + "\n" +
		"if [ -f \"$F\" ]; then chmod \"$(stat -c %a \"$F\" 2>/dev/null || stat -f %Lp \"$F\")\" \"$T\" 2>/dev/null || true; fi\n" +
		"mv -f \"$T\" \"$F\"\nprintf 'AM_TRUST_OK\\n'\n"
}

func remoteReadScript(storeQ string, paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		b.WriteString("P=" + hosts.SHQuote(p) + "\nC=$(cd -- \"$P\" 2>/dev/null && pwd -P)\n[ -n \"$C\" ] || C=$P\nprintf 'AM_P=%s\\n' \"$C\"\n")
	}
	b.WriteString("F=" + storeQ + "\n" + remoteResolveSymlink +
		"if [ -f \"$F\" ]; then printf 'AM_SUM=%s\\n' \"$(cksum < \"$F\")\"; cat \"$F\"; else printf 'AM_SUM=missing\\n'; fi\n")
	return b.String()
}

func parseRemoteRead(out string, want int) (paths []string, sum, existing string, err error) {
	rest := out
	for {
		line, tail, _ := strings.Cut(rest, "\n")
		if p, ok := strings.CutPrefix(line, "AM_P="); ok {
			paths = append(paths, p)
			rest = tail
			continue
		}
		sum, ok := strings.CutPrefix(line, "AM_SUM=")
		if !ok {
			return nil, "", "", fmt.Errorf("unexpected reply while reading the trust store: %s", strings.TrimSpace(out))
		}
		if len(paths) != want {
			return nil, "", "", fmt.Errorf("expected %d remote paths, got %d: %s", want, len(paths), strings.TrimSpace(out))
		}
		return paths, sum, tail, nil
	}
}

func (s *Service) remote(ctx context.Context, fence ports.HostFence, script string) (string, error) {
	var out string
	current, err := s.d.Auth.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		res, err := s.d.Exec.Exec(ctx, fence, script, nil)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			stderr := strings.TrimSpace(res.Stderr)
			if stderr == "" {
				stderr = "no stderr"
			}
			return fmt.Errorf("ssh %s failed (exit status: %d): %s", fence.HostID, res.ExitCode, stderr)
		}
		if res.StdoutTruncated {
			return errors.New("remote output was truncated")
		}
		out = res.Stdout
		return nil
	})
	if err != nil {
		return "", err
	}
	if !current {
		return "", fmt.Errorf("host `%s` changed while pre-trusting", fence.HostID)
	}
	return out, nil
}

func (s *Service) markRemote(ctx context.Context, fence ports.HostFence, kind, store, cwd string) error {
	file := hosts.SHQuote(store)
	for range remoteRaceAttempts {
		out, err := s.remote(ctx, fence, remoteReadScript(file, []string{cwd}))
		if err != nil {
			return err
		}
		paths, sum, existing, err := parseRemoteRead(out, 1)
		if err != nil {
			return fmt.Errorf("reading %s: %w", store, err)
		}
		next, changed, err := s.merged(kind, existing, paths)
		if err != nil || !changed {
			return err
		}
		out, err = s.remote(ctx, fence, remoteWriteScript(file, hosts.SHQuote(sum), strings.TrimSuffix(next, "\n")))
		if err != nil {
			return err
		}
		if strings.Contains(out, "AM_TRUST_OK") {
			slog.Info("pre-trusted agent workspace directories on the remote", "host", fence.HostID, "kind", kind, "store", store, "paths", paths)
			return nil
		}
		if !strings.Contains(out, "AM_TRUST_CHANGED") {
			return fmt.Errorf("writing %s did not confirm: %s", store, strings.TrimSpace(out))
		}
	}
	return fmt.Errorf("%s kept changing while pre-trusting it", store)
}
