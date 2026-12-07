//go:build !unix

package hook

import "os"

const oNoFollow = 0

func lockFile(f *os.File) error {
	return nil
}
