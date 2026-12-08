//go:build windows

package memproc

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func defaultNative(_ ports.LocalFS) NativeProbe {
	return WindowsProbe{}
}
