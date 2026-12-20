//go:build !windows

package main

func pathsEqual(a, b string) bool { return a == b }
