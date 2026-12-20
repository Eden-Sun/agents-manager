package herdr

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/go-winio"
)

var fakePipeSeq atomic.Uint64

func fakeServer(t *testing.T, handle func(conn net.Conn, req fakeReq)) string {
	t.Helper()
	address := fmt.Sprintf(`\\.\pipe\am-herdr-test-%d-%d`, os.Getpid(), fakePipeSeq.Add(1))
	ln, err := winio.ListenPipe(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					return
				}
				var req fakeReq
				if err := json.Unmarshal([]byte(line), &req); err != nil {
					return
				}
				handle(conn, req)
			}()
		}
	}()
	return address
}
