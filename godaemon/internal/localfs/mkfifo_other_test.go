//go:build !unix

package localfs

import "errors"

func mkfifoOS(path string) error {
	return errors.New("fifo unsupported")
}
