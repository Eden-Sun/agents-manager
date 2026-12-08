package rustio

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"testing"
)

func TestFormatNil(t *testing.T) {
	if got := Format(nil); got != "" {
		t.Fatalf("Format(nil) = %q, want empty", got)
	}
}

func TestFormatWrappedOSAndSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"custom", errors.New("file name contained an unexpected NUL byte"), "file name contained an unexpected NUL byte"},
		{"not exist sentinel", fs.ErrNotExist, "entity not found"},
		{"wrapped not exist", &os.PathError{Op: "open", Path: "/x", Err: fs.ErrNotExist}, "entity not found"},
		{"perm sentinel", fs.ErrPermission, "permission denied"},
		{"exist sentinel", fs.ErrExist, "entity already exists"},
		{"invalid sentinel", &os.SyscallError{Syscall: "stat", Err: fs.ErrInvalid}, "invalid input parameter"},
		{"link err invalid", &os.LinkError{Op: "link", Old: "/a", New: "/b", Err: fs.ErrInvalid}, "invalid input parameter"},
		{"deadline", os.ErrDeadlineExceeded, "timed out"},
		{"unexpected eof", io.ErrUnexpectedEOF, "unexpected end of file"},
	}
	for _, tc := range cases {
		if got := Format(tc.err); got != tc.want {
			t.Errorf("%s: Format() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFormatErrnoMatchesPlatformRust(t *testing.T) {
	if runtime.GOOS != "linux" {
		got := Format(syscall.ENOENT)
		if got == "" {
			t.Fatal("Format(ENOENT) empty")
		}
		return
	}
	cases := []struct {
		err  error
		want string
	}{
		{syscall.ENOENT, "No such file or directory (os error 2)"},
		{&os.PathError{Op: "lstat", Path: "/missing", Err: syscall.ENOENT}, "No such file or directory (os error 2)"},
		{fmt.Errorf("ctx: %w", syscall.ENOTDIR), "Not a directory (os error 20)"},
		{syscall.EACCES, "Permission denied (os error 13)"},
		{syscall.EEXIST, "File exists (os error 17)"},
		{syscall.ELOOP, "Too many levels of symbolic links (os error 40)"},
		{syscall.Errno(81), ".lib section in a.out corrupted (os error 81)"},
		{syscall.Errno(41), "Unknown error 41 (os error 41)"},
		{syscall.Errno(133), "Memory page has hardware error (os error 133)"},
		{syscall.Errno(0), "Success (os error 0)"},
	}
	for _, tc := range cases {
		if got := Format(tc.err); got != tc.want {
			t.Errorf("Format(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
