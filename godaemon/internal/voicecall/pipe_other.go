//go:build !linux

package voicecall

import "os"

func shrinkPipe(*os.File) {}
