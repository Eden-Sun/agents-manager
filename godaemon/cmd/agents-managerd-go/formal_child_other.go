//go:build !unix

package main

import "errors"

func formalForwardedSocket(_, _ string) (string, error) {
	return "", errors.New("forwarded herdr socket unavailable")
}
