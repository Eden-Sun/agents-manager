package preview

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const probeTimeout = 400 * time.Millisecond

func loopbackPortListening(port uint16, connect func(addr string) bool) bool {
	addrs := []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))), net.JoinHostPort("::1", strconv.Itoa(int(port)))}
	got := make([]bool, len(addrs))
	var wg sync.WaitGroup
	for i, a := range addrs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = connect(a)
		}()
	}
	wg.Wait()
	return got[0] || got[1]
}

func LocalPortListening(ctx context.Context, port uint16) bool {
	return loopbackPortListening(port, func(addr string) bool {
		d := net.Dialer{Timeout: probeTimeout}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
}

func LocalPortReleased(port uint16) bool {
	v4, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(int(port))))
	if err != nil {
		return false
	}
	_ = v4.Close()
	v6, err := net.Listen("tcp6", net.JoinHostPort("::", strconv.Itoa(int(port))))
	if err != nil {
		return errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)
	}
	_ = v6.Close()
	return true
}
