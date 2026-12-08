//go:build !unix

package core

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func CreateNewFolder(root, name, home, dataDir string) (string, error) {
	return "", &ports.LcError{Kind: ports.LcUnavailable, Message: "unsupported_on_windows: private shared folder ACL"}
}
