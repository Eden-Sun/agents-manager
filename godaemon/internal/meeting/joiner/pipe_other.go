//go:build !unix

package joiner

import (
	"errors"
	"os"
)

func secondHandle(*os.File) (*os.File, error) { return nil, errors.ErrUnsupported }

func keepPollable(*os.File) error { return errors.ErrUnsupported }
