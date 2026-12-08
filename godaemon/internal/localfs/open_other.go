//go:build !unix

package localfs

import "os"

func openRead(path string) (*os.File, error) {
	return os.Open(path)
}
