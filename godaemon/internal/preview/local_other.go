//go:build !unix

package preview

func portReleased(uint16) bool { return false }
