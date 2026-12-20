//go:build !windows

package main

func ensureDataDirPlatform(dir string) error {
	return nil
}
