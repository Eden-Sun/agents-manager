//go:build windows

package memproc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tcpTableOwnerPIDListener = 3
	afINET                   = 2
	afINET6                  = 23
	errorInsufficientBuffer  = 122
	tcpTableSlack            = 256
)

var procGetExtendedTcpTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

type WindowsProbe struct{}

func (WindowsProbe) ShellTree(_ context.Context, _ int32) (string, bool, error) {
	out, err := processDump()
	return out, true, err
}

func (WindowsProbe) Listen(_ context.Context, pids []int32) (string, error) {
	v4, err := extendedTCPTable(afINET)
	if err != nil {
		return "", err
	}
	v6, err := extendedTCPTable(afINET6)
	if err != nil {
		return "", err
	}
	rows := append(parseTCP4Table(v4), parseTCP6Table(v6)...)
	return formatListeners(rows, pids), nil
}

func processDump() (string, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(snap)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var b strings.Builder
	err = windows.Process32First(snap, &entry)
	for err == nil {
		name := strings.TrimSuffix(windows.UTF16ToString(entry.ExeFile[:]), ".exe")
		fmt.Fprintf(&b, "%d %d 0 %s\n", entry.ProcessID, entry.ParentProcessID, name)
		err = windows.Process32Next(snap, &entry)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return "", err
	}
	b.WriteString(markerEnv + "\n")
	return b.String(), nil
}

func extendedTCPTable(family uint32) ([]byte, error) {
	var size uint32
	var buf []byte
	for {
		var ptr uintptr
		if len(buf) > 0 {
			ptr = uintptr(unsafe.Pointer(&buf[0]))
		}
		size = uint32(len(buf))
		r, _, _ := procGetExtendedTcpTable.Call(ptr, uintptr(unsafe.Pointer(&size)), 0, uintptr(family), tcpTableOwnerPIDListener, 0)
		switch {
		case r == 0 && len(buf) > 0:
			return buf, nil
		case r == 0 || r == errorInsufficientBuffer:
			buf = make([]byte, int(size)+tcpTableSlack)
		default:
			return nil, windows.Errno(r)
		}
	}
}
