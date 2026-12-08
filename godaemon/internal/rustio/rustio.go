package rustio

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func Format(err error) string {
	if err == nil {
		return ""
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		msg := errno.Error()
		if n, ok := strings.CutPrefix(msg, "errno "); ok {
			msg = unknownErrnoMsg(n)
		}
		return capitalizeASCII(msg) + " (os error " + strconv.Itoa(int(errno)) + ")"
	}
	unwrapped := unwrapOS(err)
	switch {
	case errors.Is(unwrapped, fs.ErrNotExist):
		return "entity not found"
	case errors.Is(unwrapped, fs.ErrPermission):
		return "permission denied"
	case errors.Is(unwrapped, fs.ErrExist):
		return "entity already exists"
	case errors.Is(unwrapped, fs.ErrInvalid):
		return "invalid input parameter"
	case errors.Is(unwrapped, os.ErrDeadlineExceeded):
		return "timed out"
	case errors.Is(unwrapped, io.ErrUnexpectedEOF):
		return "unexpected end of file"
	default:
		return unwrapped.Error()
	}
}

func unwrapOS(err error) error {
	for {
		switch e := err.(type) {
		case *os.PathError:
			if e.Err == nil {
				return err
			}
			err = e.Err
		case *os.LinkError:
			if e.Err == nil {
				return err
			}
			err = e.Err
		case *os.SyscallError:
			if e.Err == nil {
				return err
			}
			err = e.Err
		default:
			return err
		}
	}
}

func capitalizeASCII(s string) string {
	if len(s) == 0 || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
