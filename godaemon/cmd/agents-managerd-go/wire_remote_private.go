package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func (c *core) writeRemotePrivateFile(ctx context.Context, fence ports.HostFence, dir, name string, data []byte) error {
	if c.rt.Mode != ports.ModeLive || name != "claude-settings.json" || fence.HostID == hosts.LocalHost {
		return admin.ErrUnavailable
	}
	conn := c.share.conns.ForFence(fence)
	if !conn.IsConnected() {
		return admin.ErrUnavailable
	}
	permit, err := admin.AcquireSlot(ctx, conn.Name(), admin.TimeoutQuick)
	if err != nil {
		return admin.ErrUnavailable
	}
	defer permit.Release()
	base := admin.ScriptCommonHeader() + "\nset -e\nD=" + hosts.SHQuote(dir) + "\ntmp=./.settings-" + rand.Text() + "\n"
	stage := base + `mkdir -m 700 -p "$D"
am_enter_dir
set -C
cat > "$tmp"
chmod 600 "$tmp"
`
	publish := base + `am_enter_dir
test -f "$tmp" && test ! -L "$tmp" || exit 1
test ! -d claude-settings.json
IFS= read -r expected
if command -v sha256sum >/dev/null 2>&1; then sum=$(sha256sum < "$tmp"); else sum=$(shasum -a 256 < "$tmp"); fi
test "${sum%% *}" = "$expected"
mv -f "$tmp" claude-settings.json
printf 'committed'
`
	run := func(script string, stdin []byte) ([]byte, error) {
		var out []byte
		ran, err := conn.Auth.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
			if ctx.Err() != nil || !conn.IsConnected() {
				return admin.ErrUnavailable
			}
			var e error
			out, e = conn.IO.Exec(ctx, fence, script, stdin, admin.TimeoutQuick)
			return e
		})
		if !ran || err != nil {
			return nil, admin.ErrUnavailable
		}
		return out, nil
	}
	if _, err := run(stage, data); err == nil {
		out, err := run(publish, fmt.Appendf(nil, "%x\n", sha256.Sum256(data)))
		if err == nil && string(out) == "committed" {
			return nil
		}
	}
	_, _ = run(base+"am_enter_dir\nrm -f \"$tmp\"\n", nil)
	return admin.ErrUnavailable
}
