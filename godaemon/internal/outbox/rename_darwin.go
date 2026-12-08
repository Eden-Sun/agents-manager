package outbox

import (
	"errors"
	"os"
)

const deleteSupported = false

func renameNoReplace(from *os.File, old string, to *os.File, neu string) error {
	return errors.ErrUnsupported
}
