//go:build !unix

package outbox

import (
	"os"
)

const deleteSupported = false

func ListLocal(dataDir, botID string, now int64) (Listing, bool) {
	return Listing{}, false
}

func OpenDownload(dataDir, botID, requested string) (*os.File, string, bool) {
	return nil, "", false
}

func DownloadSize(f *os.File) (int64, bool) {
	return 0, false
}

func DeleteSupported() bool {
	return deleteSupported
}

func DeleteLocal(dataDir, botID, requested string) bool {
	return false
}

func ResolveImage(projectPath, cwd, requested string) (*os.File, string, bool) {
	return nil, "", false
}

func ReadImage(f *os.File) ([]byte, bool) {
	return nil, false
}
