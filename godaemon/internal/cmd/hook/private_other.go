//go:build !unix && !windows

package hook

import "os"

const oNoFollow = 0

func appendPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}

func lockFile(f *os.File) error {
	return nil
}
