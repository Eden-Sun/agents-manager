package remote

import (
	"bufio"
	"bytes"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func bufioOf(b []byte) *bufio.Reader { return bufio.NewReader(bytes.NewReader(b)) }

func shq(s string) string { return hosts.SHQuote(s) }
