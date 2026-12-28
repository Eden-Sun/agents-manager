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
	Landed   int64
	Version  string
}

func ScanChecked(*os.File) ([]ShareEntry, bool) { return nil, false }

func OpenShareDir(string, string) (*os.File, bool, error) {
	return nil, false, errors.New("share outbox needs handle-relative filesystem")
}

type ShareFileErr int

const (
	ShareFileOK ShareFileErr = iota
	ShareFileNotFound
	ShareFileTooLarge
	ShareFileUnavailable
)

func OpenShareFile(string, string, string) (*os.File, string, int64, ShareFileErr) {
	return nil, "", 0, ShareFileUnavailable
}
