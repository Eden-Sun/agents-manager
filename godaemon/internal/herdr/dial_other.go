//go:build !unix && !windows

package herdr

import (
	"context"
	"errors"
	"net"
	"time"
)

func dialHerdr(_ context.Context, socket string, _ time.Time) (net.Conn, error) {
	return nil, &HerdrUnreachable{Socket: socket, Err: errors.New("unsupported platform: herdr socket dial")}
}

func SocketPresent(ctx context.Context, files socketFS, path string) bool {
	_, err := files.Stat(ctx, path)
	return err == nil
}
