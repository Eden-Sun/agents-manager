package memproc

import (
	"encoding/binary"
	"testing"
)

func tcp4Row(addr [4]byte, port uint16, pid uint32) []byte {
	row := make([]byte, mibTCP4RowSize)
	copy(row[4:8], addr[:])
	binary.BigEndian.PutUint16(row[8:10], port)
	binary.NativeEndian.PutUint32(row[20:24], pid)
	return row
}

func tcp6Row(addr [16]byte, port uint16, pid uint32) []byte {
	row := make([]byte, mibTCP6RowSize)
	copy(row[0:16], addr[:])
	binary.BigEndian.PutUint16(row[20:22], port)
	binary.NativeEndian.PutUint32(row[52:56], pid)
	return row
}

func table(count uint32, rows ...[]byte) []byte {
	buf := make([]byte, 4)
	binary.NativeEndian.PutUint32(buf, count)
	for _, r := range rows {
		buf = append(buf, r...)
	}
	return buf
}

func TestWindowsTCPTablesDecodeOwnersAndPorts(t *testing.T) {
	v4 := table(2,
		tcp4Row([4]byte{127, 0, 0, 1}, 8080, 42),
		tcp4Row([4]byte{0, 0, 0, 0}, 3000, 43),
	)
	v6 := table(1, tcp6Row([16]byte{15: 1}, 80, 42))
	rows := append(parseTCP4Table(v4), parseTCP6Table(v6)...)
	if got, want := formatListeners(rows, nil), "p42\nn127.0.0.1:8080\np43\nn0.0.0.0:3000\np42\nn[::1]:80\n"; got != want {
		t.Fatalf("formatListeners\n got: %q\nwant: %q", got, want)
	}
	if got, want := formatListeners(rows, []int32{42}), "p42\nn127.0.0.1:8080\np42\nn[::1]:80\n"; got != want {
		t.Fatalf("filtered\n got: %q\nwant: %q", got, want)
	}
	if got := formatListeners(rows, []int32{-1}); got != "" {
		t.Fatalf("negative pids select nothing, got %q", got)
	}
}

func TestWindowsTCPTableClampsToTheBuffer(t *testing.T) {
	short := table(5, tcp4Row([4]byte{127, 0, 0, 1}, 1, 7))
	if rows := parseTCP4Table(short); len(rows) != 1 {
		t.Fatalf("count larger than the buffer must be clamped, got %d rows", len(rows))
	}
	if rows := parseTCP4Table([]byte{1, 2}); len(rows) != 0 {
		t.Fatalf("a header shorter than 4 bytes has no rows, got %d", len(rows))
	}
}
