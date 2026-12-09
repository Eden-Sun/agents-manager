//go:build unix

package rewind

import (
	"os"
	"syscall"
)

func openAnchorFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_APPEND|syscall.O_NOFOLLOW, 0)
}
