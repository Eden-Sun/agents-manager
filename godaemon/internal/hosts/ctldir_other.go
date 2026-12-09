//go:build !unix

package hosts

import (
	"errors"
	"os"
	"path/filepath"
)

func ShortDir(slug string, hasSlug bool) string {
	root := filepath.Join(os.TempDir(), "agents-manager-ssh")
	if hasSlug {
		return filepath.Join(root, slug)
	}
	return root
}

func EnsurePrivateDir(_ string) error {
	return errors.New("unsupported on this platform: SSH control directory")
}
