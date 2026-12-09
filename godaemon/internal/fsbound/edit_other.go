//go:build !unix

package fsbound

import "os"

func OpenEditTarget(root *os.File, parts []string, mode EditMode, maxBytes int64) (*os.File, error) {
	return nil, ErrEditUnsupported
}

func ReplaceContent(f *os.File, data []byte) error {
	return ErrEditUnsupported
}
