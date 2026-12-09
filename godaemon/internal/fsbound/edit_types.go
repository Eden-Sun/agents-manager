package fsbound

import "errors"

type EditMode int

const (
	EditRead EditMode = iota
	EditWrite
	EditCreate
)

var (
	ErrEditUnresolved   = errors.New("path cannot be resolved")
	ErrEditRefused      = errors.New("path open refused")
	ErrEditNotEditable  = errors.New("only single-link regular files are editable")
	ErrEditTooLarge     = errors.New("file size limit exceeded")
	ErrEditPathRequired = errors.New("file path required")
	ErrEditUnsupported  = errors.New("editor unsupported on this platform")
)
