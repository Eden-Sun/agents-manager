package config

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func canonicalForCompare(p string) string {
	if long, err := longPathName(p); err == nil {
		return long
	}
	dir := filepath.Dir(p)
	if dir == p {
		return p
	}
	return filepath.Join(canonicalForCompare(dir), filepath.Base(p))
}

func longPathName(p string) (string, error) {
	src, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	for size := uint32(260); ; size *= 2 {
		buf := make([]uint16, size)
		n, err := windows.GetLongPathName(src, &buf[0], size)
		if err != nil {
			return "", err
		}
		if n < size {
			return windows.UTF16ToString(buf[:n]), nil
		}
	}
}
