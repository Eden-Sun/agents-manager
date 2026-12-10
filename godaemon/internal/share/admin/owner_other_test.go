//go:build !unix

package admin

import "os"

func ownedByMe(os.FileInfo) bool { return true }
