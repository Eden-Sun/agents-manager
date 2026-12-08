package memproc

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"
)

const (
	mibTCPTableHeaderSize = 4
	mibTCP4RowSize        = 24
	mibTCP6RowSize        = 56
)

type tcpListener struct {
	pid  uint32
	addr string
}

func parseTCP4Table(buf []byte) []tcpListener {
	return parseTCPRows(buf, mibTCP4RowSize, func(row []byte) tcpListener {
		ip := netip.AddrFrom4([4]byte(row[4:8]))
		port := binary.BigEndian.Uint16(row[8:10])
		return tcpListener{pid: binary.NativeEndian.Uint32(row[20:24]), addr: fmt.Sprintf("%s:%d", ip, port)}
	})
}

func parseTCP6Table(buf []byte) []tcpListener {
	return parseTCPRows(buf, mibTCP6RowSize, func(row []byte) tcpListener {
		ip := netip.AddrFrom16([16]byte(row[0:16]))
		port := binary.BigEndian.Uint16(row[20:22])
		return tcpListener{pid: binary.NativeEndian.Uint32(row[52:56]), addr: fmt.Sprintf("[%s]:%d", ip, port)}
	})
}

func parseTCPRows(buf []byte, rowSize int, row func([]byte) tcpListener) []tcpListener {
	if len(buf) < mibTCPTableHeaderSize {
		return nil
	}
	n := int(binary.NativeEndian.Uint32(buf[:mibTCPTableHeaderSize]))
	if avail := (len(buf) - mibTCPTableHeaderSize) / rowSize; n > avail {
		n = avail
	}
	out := make([]tcpListener, 0, n)
	for i := 0; i < n; i++ {
		off := mibTCPTableHeaderSize + i*rowSize
		out = append(out, row(buf[off:off+rowSize]))
	}
	return out
}

func formatListeners(rows []tcpListener, pids []int32) string {
	var wanted map[uint32]bool
	if pids != nil {
		wanted = make(map[uint32]bool, len(pids))
		for _, pid := range pids {
			if pid >= 0 {
				wanted[uint32(pid)] = true
			}
		}
	}
	var b strings.Builder
	for _, r := range rows {
		if wanted != nil && !wanted[r.pid] {
			continue
		}
		fmt.Fprintf(&b, "p%d\nn%s\n", r.pid, r.addr)
	}
	return b.String()
}
