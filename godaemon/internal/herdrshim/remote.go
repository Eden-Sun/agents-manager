package herdrshim

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const RemoteSyncTimeout = 60 * time.Second

const remoteSyncRemoteShell = "/bin/sh -s"

const remoteSyncPrologue = `T=$(mktemp -d "${TMPDIR:-/tmp}/am-shim-sync.XXXXXX") || { echo AM_SHIM_SYNC_FAILED mktemp; exit 1; }
trap 'rm -rf "$T"' EXIT
`

const remoteSyncLoop = `for D in @DIRS@; do
    [ -d "$D" ] || { [ "@CREATE@" = 1 ] && mkdir -p "$D" || continue; }
    B="$D/bin"
    [ -d "$B" ] || { [ "@CREATE@" = 1 ] && mkdir -p "$B" || continue; }
    for stale_tmp in "$B"/.*.tmp-*; do
        [ -e "$stale_tmp" ] || continue
        find "$stale_tmp" -mmin +10 -exec rm -f {} + 2>/dev/null
    done
    for name in @LIST@; do
        f="$B/$name"
        if [ ! -f "$f" ]; then
            [ "@CREATE@" = 1 ] || { [ "$name" = agm ] && [ -f "$B/herdr" ]; } || continue
        elif cmp -s "$T/$name" "$f"; then
            chmod 755 "$f" 2>/dev/null
            continue
        fi
        tmp=$(mktemp "$B/.$name.tmp-XXXXXX") || { echo "AM_SHIM_FAILED $D $name"; continue; }
        if cp "$T/$name" "$tmp" && chmod 755 "$tmp" && mv -f "$tmp" "$f"; then
            echo "AM_SHIM_UPDATED $D $name"
        else
            rm -f "$tmp"
            echo "AM_SHIM_FAILED $D $name"
        fi
    done
done
echo AM_SHIM_SYNC_DONE
`

type RemoteSync struct {
	Updated []string
	Failed  []string
}

func RemoteSyncScript(botDirs []string, names []string, createMissing bool) (string, error) {
	return remoteSyncScript(Shims(), botDirs, names, createMissing)
}

func shimHeredoc(sh Shim) (string, error) {
	if !strings.HasSuffix(sh.Content, "\n") {
		return "", fmt.Errorf("shim %s must end with a newline for the heredoc", sh.Name)
	}
	return fmt.Sprintf("cat > \"$T/%[1]s\" <<'AM_SHIM_EOF_%[1]s'\n%[2]sAM_SHIM_EOF_%[1]s\n", sh.Name, sh.Content) +
		fmt.Sprintf("[ \"$(wc -c < \"$T/%[1]s\" | tr -d ' ')\" = %[2]d ] || { echo AM_SHIM_SYNC_FAILED truncated %[1]s; exit 1; }\n", sh.Name, len(sh.Content)), nil
}

func remoteSyncScript(table []Shim, botDirs []string, names []string, createMissing bool) (string, error) {
	for _, n := range names {
		if !hasShim(table, n) {
			return "", fmt.Errorf("unknown shim %q: the Go shim table does not carry it yet", n)
		}
	}
	var b strings.Builder
	b.WriteString(remoteSyncPrologue)
	wanted := make([]Shim, 0, len(table))
	for _, sh := range table {
		if contains(names, sh.Name) {
			wanted = append(wanted, sh)
		}
	}
	for _, sh := range wanted {
		block, err := shimHeredoc(sh)
		if err != nil {
			return "", err
		}
		b.WriteString(block)
	}
	quoted := make([]string, 0, len(botDirs))
	for _, d := range botDirs {
		quoted = append(quoted, hosts.SHQuote(d))
	}
	list := make([]string, 0, len(wanted))
	for _, sh := range wanted {
		list = append(list, sh.Name)
	}
	create := ""
	if createMissing {
		create = "1"
	}
	loop := strings.NewReplacer(
		"@DIRS@", strings.Join(quoted, " "),
		"@CREATE@", create,
		"@LIST@", strings.Join(list, " "),
	).Replace(remoteSyncLoop)
	b.WriteString(loop)
	return b.String(), nil
}

func ParseRemoteSync(out string) (RemoteSync, error) {
	lines := rustLines(out)
	for _, l := range lines {
		if strings.HasPrefix(l, "AM_SHIM_SYNC_FAILED") {
			return RemoteSync{}, fmt.Errorf("remote shim sync gave up: %s", l)
		}
	}
	done := false
	for _, l := range lines {
		if l == "AM_SHIM_SYNC_DONE" {
			done = true
			break
		}
	}
	if !done {
		return RemoteSync{}, fmt.Errorf("remote shim sync did not confirm:\n%s", strings.TrimSpace(out))
	}
	var r RemoteSync
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, "AM_SHIM_UPDATED "); ok {
			r.Updated = append(r.Updated, rest)
		} else if rest, ok := strings.CutPrefix(l, "AM_SHIM_FAILED "); ok {
			r.Failed = append(r.Failed, rest)
		}
	}
	return r, nil
}

func SyncRemote(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence, botDirs []string, names []string, createMissing bool) (RemoteSync, error) {
	script, err := RemoteSyncScript(botDirs, names, createMissing)
	if err != nil {
		return RemoteSync{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, RemoteSyncTimeout)
	defer cancel()
	res, err := exec.Exec(ctx, fence, remoteSyncRemoteShell, []byte(script))
	if err != nil {
		return RemoteSync{}, fmt.Errorf("run ssh %s: %w", fence.HostID, err)
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = "no stderr"
		}
		return RemoteSync{}, fmt.Errorf("ssh %s failed (exit %d): %s", fence.HostID, res.ExitCode, msg)
	}
	return ParseRemoteSync(res.Stdout)
}

func rustLines(s string) []string {
	var out []string
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return append(out, s)
		}
		out = append(out, strings.TrimSuffix(s[:i], "\r"))
		s = s[i+1:]
	}
	return out
}

func hasShim(table []Shim, name string) bool {
	for _, sh := range table {
		if sh.Name == name {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
