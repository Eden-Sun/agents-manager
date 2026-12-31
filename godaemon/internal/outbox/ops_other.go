//go:build !unix

package outbox

import (
	"errors"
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

func CheckDownload(f *os.File) (int64, error) {
	return 0, errors.ErrUnsupported
}

func DeleteFromOutbox(dataDir, botID string, parts []string) error {
	return errors.ErrUnsupported
}

func DeleteAttachment(dataDir, botID, name string) error {
	return errors.ErrUnsupported
}

func ShareUsage(dataDir, botID string) map[string]any {
	return shareUsageJSON(Usage{})
}

func ListExpiredLocal(dataDir, botID string, keepDays int) ([]ExpiredFile, bool) {
	return nil, false
}

func RestoreExpiredLocal(dataDir, botID, requested string) (string, error) {
	return "", errors.ErrUnsupported
}
