//go:build !unix

package outbox

import (
	"errors"
	"os"
)

type ShareEntry struct {
	Name     string
	Size     uint64
	Modified int64
	Version  string
}

func ScanChecked(*os.File) ([]ShareEntry, bool) { return nil, false }

func OpenShareDir(string, string) (*os.File, bool, error) {
	return nil, false, errors.New("share outbox needs handle-relative filesystem")
}
