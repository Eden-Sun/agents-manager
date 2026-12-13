package herdr

import (
	"bufio"
	"errors"
	"fmt"
)

const maxLineBytes = 64 << 20

var errLineTooLong = fmt.Errorf("herdr sent a line longer than %d MiB; dropping the stream", maxLineBytes>>20)

func readLine(r *bufio.Reader) (string, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(line)+len(frag) > maxLineBytes {
			return "", errLineTooLong
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append(line, frag...)
			continue
		}
		if line == nil {
			return string(frag), err
		}
		return string(append(line, frag...)), err
	}
}
