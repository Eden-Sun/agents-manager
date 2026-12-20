//go:build windows

package herdr

import (
	"context"
	"net"
	"time"

	"github.com/Microsoft/go-winio"
)

func dialHerdr(ctx context.Context, socket string, deadline time.Time) (net.Conn, error) {
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	return winio.DialPipeContext(ctx, pipeAddress(socket))
}

func SocketPresent(ctx context.Context, files socketFS, path string) bool {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	conn, err := winio.DialPipeContext(ctx, pipeAddress(path))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
