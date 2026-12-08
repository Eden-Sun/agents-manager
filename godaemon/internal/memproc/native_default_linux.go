//go:build linux

package memproc

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func defaultNative(fs ports.LocalFS) NativeProbe {
	return &ProcFS{FS: fs}
}
