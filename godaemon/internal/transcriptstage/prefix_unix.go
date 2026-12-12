//go:build unix

package transcriptstage

import "os"

func IsPrefixOf(a, b *os.File) (bool, error) { return isPrefixOf(a, b) }
