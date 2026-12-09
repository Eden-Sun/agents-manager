//go:build !unix

package rewind

import (
	"errors"
	"os"
)

func openAnchorFile(path string) (*os.File, error) {
	return nil, errors.New("transcript rewind point is not supported on this platform")
}
