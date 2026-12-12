package clihooks

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	remoteRaceAttempts = 2
	remoteReadLimit    = 8 << 20

	remoteResolveSymlinkSH = "while [ -L \"$F\" ]; do\n" +
		"_R=$(readlink -f -- \"$F\" 2>/dev/null || realpath -- \"$F\" 2>/dev/null || true)\n" +
		"if [ -n \"$_R\" ]; then F=\"$_R\"; break; fi\n" +
		"_T=$(readlink -- \"$F\" 2>/dev/null || true)\n" +
		"_P=\"\"\n" +
		"case \"$_T\" in\n" +
		"/*) _P=\"$_T\" ;;\n" +
		"?*) _D=$(cd -P -- \"$(dirname -- \"$F\")\" 2>/dev/null && cd -P -- \"$(dirname -- \"$_T\")\" 2>/dev/null && pwd -P)\n" +
		"[ -n \"$_D\" ] && _P=\"$_D/$(basename -- \"$_T\")\" ;;\n" +
		"esac\n" +
		"[ -n \"$_P\" ] && [ \"$_P\" != \"$F\" ] || break\n" +
		"F=\"$_P\"\n" +
		"done\n"
)

type Remote struct {
	Exec  ports.HostExecPort
	Fence ports.HostFence
	Home  func(ctx context.Context) (string, error)
}

func (r Remote) run(ctx context.Context, script string) (string, error) {
	res, err := r.Exec.Exec(ctx, r.Fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		if stderr == "" {
			stderr = "no stderr"
		}
		return "", errors.New("ssh " + r.Fence.HostID + " failed (exit " + strconv.Itoa(int(res.ExitCode)) + "): " + stderr)
	}
	if res.StdoutTruncated {
		return "", errors.New("remote output exceeded the limit and was truncated")
	}
	return res.Stdout, nil
}

func remoteReadScript(store string) string {
	return "F=" + hosts.SHQuote(store) + "\n" + remoteResolveSymlinkSH +
		"if [ -f \"$F\" ]; then printf 'AM_SUM=%s\\n' \"$(cksum < \"$F\")\"; cat \"$F\"; else printf 'AM_SUM=missing\\n'; fi\n"
}

type remoteUpdateGuard struct {
	path string
	sum  string
}

func remoteUpdateScript(store, sum, body string, guard *remoteUpdateGuard) string {
	delim := "AM_UPDATE_EOF"
	for strings.Contains(body, delim) {
		delim += "_"
	}
	check := ""
	if guard != nil {
		check = "F=" + hosts.SHQuote(guard.path) + "\n" + remoteResolveSymlinkSH +
			"cur=missing\nif [ -f \"$F\" ]; then cur=$(cksum < \"$F\"); fi\n" +
			"if [ \"$cur\" != " + hosts.SHQuote(guard.sum) + " ]; then printf 'AM_UPDATE_CHANGED\\n'; exit 0; fi\n"
	}
	return "set -e\n" + check + "F=" + hosts.SHQuote(store) + "\n" + remoteResolveSymlinkSH +
		"D=$(dirname \"$F\")\nmkdir -p \"$D\"\ncur=missing\nif [ -f \"$F\" ]; then cur=$(cksum < \"$F\"); fi\n" +
		"if [ \"$cur\" != " + hosts.SHQuote(sum) + " ]; then printf 'AM_UPDATE_CHANGED\\n'; exit 0; fi\n" +
		"T=\"$D/.$(basename \"$F\").am-update.$$.tmp\"\ntrap 'rm -f \"$T\"' EXIT\numask 077\ncat > \"$T\" <<'" + delim + "'\n" + body + "\n" + delim + "\n" +
		"if [ -f \"$F\" ]; then chmod \"$(stat -c %a \"$F\" 2>/dev/null || stat -f %Lp \"$F\")\" \"$T\" 2>/dev/null || true; fi\n" +
		"mv -f \"$T\" \"$F\"\nprintf 'AM_UPDATE_OK\\n'\n"
}

func (r Remote) read(ctx context.Context, store string) (sum, text string, err error) {
	out, err := r.run(ctx, remoteReadScript(store))
	if err != nil {
		return "", "", fmt.Errorf("reading %s: %w", store, err)
	}
	line, rest, _ := strings.Cut(out, "\n")
	sum, ok := strings.CutPrefix(line, "AM_SUM=")
	if !ok {
		return "", "", errors.New("reading " + store + ": unexpected reply while reading the trust store: " + strings.TrimSpace(out))
	}
	return sum, rest, nil
}

func (r Remote) ReadText(ctx context.Context, path string) (string, error) {
	_, text, err := r.read(ctx, path)
	return text, err
}

func checkRemoteReadSize(store, next string) error {
	body := strings.TrimSuffix(next, "\n") + "\n"
	header := len("AM_SUM=") + 10 + 1 + len(strconv.Itoa(len(body))) + 1
	if len(body)+header > remoteReadLimit {
		return fmt.Errorf("writing %s would exceed the remote read limit", store)
	}
	return nil
}

func (r Remote) preflightFile(ctx context.Context, path string, merge MergeFunc) error {
	text, err := r.ReadText(ctx, path)
	if err != nil {
		return err
	}
	next, changed, err := merge(text)
	if err != nil || !changed {
		return err
	}
	return checkRemoteReadSize(path, next)
}

func (r Remote) UpdateFile(ctx context.Context, store string, merge MergeFunc) (bool, error) {
	return r.updateFile(ctx, store, merge, nil)
}

func (r Remote) updateFile(ctx context.Context, store string, merge MergeFunc, guard *remoteUpdateGuard) (bool, error) {
	for range remoteRaceAttempts {
		sum, existing, err := r.read(ctx, store)
		if err != nil {
			return false, err
		}
		next, changed, err := merge(existing)
		if err != nil {
			return false, errors.New("merging into " + store + ": " + err.Error())
		}
		if !changed {
			return false, nil
		}
		if err := checkRemoteReadSize(store, next); err != nil {
			return false, err
		}
		out, err := r.run(ctx, remoteUpdateScript(store, sum, strings.TrimSuffix(next, "\n"), guard))
		if err != nil {
			return false, err
		}
		if strings.Contains(out, "AM_UPDATE_OK") {
			return true, nil
		}
		if !strings.Contains(out, "AM_UPDATE_CHANGED") {
			return false, errors.New("writing " + store + " did not confirm: " + strings.TrimSpace(out))
		}
	}
	return false, errors.New(store + " kept changing while updating it")
}
