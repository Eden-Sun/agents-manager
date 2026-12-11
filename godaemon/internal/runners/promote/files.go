package promote

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Request struct {
	Name   *string `json:"name"`
	Model  *string `json:"model"`
	Effort *string `json:"effort"`
}

func up(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func refuse(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}

func copyFailed(msg string) *ports.LcError {
	return refuse("transcript_copy_failed", map[string]any{"message": msg})
}

func CwdKey(cwd string) string {
	var b strings.Builder
	for _, c := range cwd {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func ConfigDirOf(env map[string]string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	if d := strings.TrimSpace(env["CLAUDE_CONFIG_DIR"]); d != "" {
		return config.ExpandHome(d, home), true
	}
	return home + "/.claude", true
}

type FileIdentity struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

type FileVersion struct {
	Identity  FileIdentity
	Len       int64
	Mtime     int64
	MtimeNsec int64
	Ctime     int64
	CtimeNsec int64
}

func statOf(f *os.File) (*syscall.Stat_t, int64, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, 0, errors.New("no unix stat")
	}
	return st, fi.Size(), nil
}

func FileIdentityOf(f *os.File) (FileIdentity, error) {
	st, _, err := statOf(f)
	if err != nil {
		return FileIdentity{}, err
	}
	return FileIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, nil
}

func FileVersionOf(f *os.File) (FileVersion, error) {
	st, size, err := statOf(f)
	if err != nil {
		return FileVersion{}, err
	}
	mt, ct := statTimes(st)
	return FileVersion{
		Identity: FileIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino)},
		Len:      size,
		Mtime:    mt.Sec, MtimeNsec: mt.Nsec,
		Ctime: ct.Sec, CtimeNsec: ct.Nsec,
	}, nil
}

var ErrInvalidData = errors.New("invalid data")

func ValidateCompleteTranscript(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() == 0 {
		return fmt.Errorf("%w: empty Claude transcript", ErrInvalidData)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 && err == io.EOF {
			return nil
		}
		if err != nil && err != io.EOF {
			return err
		}
		if len(line) == 0 || line[len(line)-1] != '\n' {
			return fmt.Errorf("%w: transcript ends with an incomplete JSONL record", ErrInvalidData)
		}
		line = bytes.TrimSuffix(line[:len(line)-1], []byte("\r"))
		if len(line) > 0 {
			var v any
			if err := json.Unmarshal(line, &v); err != nil {
				return fmt.Errorf("%w: incomplete JSONL record: %v", ErrInvalidData, err)
			}
		}
	}
}
