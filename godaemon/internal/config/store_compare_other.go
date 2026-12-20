//go:build !windows

package config

func canonicalForCompare(p string) string { return p }
