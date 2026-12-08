//go:build !unix

package core

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func CreateNewFolder(root, name, home, dataDir string) (string, error) {
	return "", &ports.LcError{Kind: ports.LcUnavailable, Message: "unsupported_on_windows: private shared folder ACL"}
}

func EnsureInbox(folder string) (*os.File, error) {
	return nil, &ports.LcError{Kind: ports.LcUnavailable, Message: "unsupported_on_windows: fd-anchored inbox I/O"}
}

func Instructions(folder string) string {
	return ""
}
