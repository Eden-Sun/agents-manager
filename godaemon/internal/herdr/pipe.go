package herdr

import (
	"context"
	"io/fs"
	"strings"
)

type socketFS interface {
	Stat(ctx context.Context, path string) (fs.FileInfo, error)
}

const pipePrefix = `\\.\pipe\`

func pipeAddress(path string) string {
	if strings.HasPrefix(path, pipePrefix) {
		return path
	}
	return pipePrefix + path
}
