//go:build !unix

package portal

func boundFileExists(string, string) bool { return false }
