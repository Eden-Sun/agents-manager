//go:build unix

package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func CreateNewFolder(root, name, home, dataDir string) (string, error) {
	if err := CheckNewFolderName(name); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o777); err != nil {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("share folders root %s: %v", root, err), Cause: err}
	}
	root = canonicalFolder(root)
	if reason, bad := UnsafeFolderReason(root, canonicalFolder(home), canonicalFolder(dataDir)); bad {
		return "", folderBad(fmt.Sprintf("[share] folders_root 的位置不行：%s", reason))
	}
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", ports.NewLcConflict("folder_exists", map[string]any{
				"path":    dir,
				"message": "這個名字的資料夾已經有了；要用它請選「既有資料夾」，不然換個名字",
			})
		}
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("create share folder %s: %v", dir, err), Cause: err}
	}
	return dir, nil
}
