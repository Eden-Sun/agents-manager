//go:build unix

package herdr

import (
	"context"
	"net"
	"time"
)

func dialHerdr(ctx context.Context, socket string, deadline time.Time) (net.Conn, error) {
	var dialer net.Dialer
	if !deadline.IsZero() {
		dialer.Timeout = time.Until(deadline)
	}
	return dialer.DialContext(ctx, "unix", socket)
}

func SocketPresent(ctx context.Context, files socketFS, path string) bool {
	_, err := files.Stat(ctx, path)
	return err == nil
}
