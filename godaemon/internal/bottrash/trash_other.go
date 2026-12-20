//go:build !unix && !windows

package bottrash

import (
	"errors"
	"os"
	"time"
)

var ErrUnsupported = errors.New("trusted trash directory is not supported on this platform")

func OpenRoot(string) (*os.File, error)                   { return nil, ErrUnsupported }
func MoveIn(string, string, string) (string, bool, error) { return "", false, ErrUnsupported }
func MoveInKind(string, string, string, string) (string, bool, error) {
	return "", false, ErrUnsupported
}
func Latest(string, string, string) (string, bool)         { return "", false }
func Restore(string, string, string) (string, bool, error) { return "", false, ErrUnsupported }
func RestoreKind(string, string, string, string) (string, bool, error) {
	return "", false, ErrUnsupported
}
func Entries(string) []Entry                    { return nil }
func KnownIn(string) map[string]struct{}        { return map[string]struct{}{} }
func DirSize(string) uint64                     { return 0 }
func Remove(*os.File, string) bool              { return false }
func TakeAside(*os.File, string) (string, bool) { return "", false }
func GC(string, time.Duration) int              { return 0 }
func GCWithCap(string, time.Duration, uint64, map[string]struct{}) (int, int) {
	return 0, 0
}
