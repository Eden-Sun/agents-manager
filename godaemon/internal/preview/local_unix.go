//go:build unix

package preview

import (
	"context"
	"errors"
	"net"
	"strconv"
	"syscall"
)

func bindOnce(network, addr string) error {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
		}); err != nil {
			return err
		}
		return serr
	}}
	l, err := lc.Listen(context.Background(), network, addr)
	if err != nil {
		return err
	}
	return l.Close()
}

func portReleased(port uint16) bool {
	p := strconv.Itoa(int(port))
	if bindOnce("tcp4", "0.0.0.0:"+p) != nil {
		return false
	}
	err := bindOnce("tcp6", "[::]:"+p)
	return err == nil || errors.Is(err, syscall.EAFNOSUPPORT)
}
