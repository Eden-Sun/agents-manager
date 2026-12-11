//go:build !unix

package tools

import (
	"errors"
	"os"
)

type localEditor struct {
	root string
	dir  *os.File
}

var errLocalUnsupported = errors.New("API bot tool sandbox is not supported on this platform")

func newLocalEditor(string) (*localEditor, error) { return nil, errLocalUnsupported }

func (e *localEditor) close() error { return nil }

func (e *localEditor) execute(map[string]any) (string, error) { return "", errLocalUnsupported }
