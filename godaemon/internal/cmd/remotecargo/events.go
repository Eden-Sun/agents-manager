package remotecargo

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const (
	eventFile     = "remote-cargo-events.jsonl"
	eventLockFile = "remote-cargo-events.lock"
	eventMaxBytes = 5 * 1024 * 1024
	eventMaxLine  = 512
)

type remoteEvent struct {
	Ts         string  `json:"ts"`
	CallID     string  `json:"call_id"`
	BotID      *string `json:"bot_id"`
	Host       string  `json:"host"`
	Phase      string  `json:"phase"`
	Outcome    string  `json:"outcome"`
	SharedWait *uint64 `json:"shared_wait_secs"`
	SlotWait   *uint64 `json:"slot_wait_secs"`
}

type recordOutcome int

const (
	recordedOK recordOutcome = iota + 1
	recordLockBusy
	recordLineTooLong
	recordIOError
)

func recordEvent(w io.Writer, dataDir string, ev remoteEvent) recordOutcome {
	out, err := appendEvent(dataDir, ev)
	switch {
	case err != nil:
		fmt.Fprintf(w, "agents-manager: 記錄 remote-cargo 事件失敗（%v），略過（不影響建置）\n", err)
		return recordIOError
	case out == recordLockBusy:
		fmt.Fprintln(w, "agents-manager: remote-cargo 事件鎖忙，略過記錄（承認漏事件，不影響建置）")
	}
	return out
}

func appendEvent(dataDir string, ev remoteEvent) (recordOutcome, error) {
	line, err := json.Marshal(ev)
	if err != nil {
		return recordIOError, err
	}
	line = append(line, '\n')
	if len(line) > eventMaxLine {
		return recordLineTooLong, nil
	}
	lock, err := os.OpenFile(filepath.Join(dataDir, eventLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return recordIOError, err
	}
	defer lock.Close()
	if err := os.Chmod(lock.Name(), 0o600); err != nil {
		return recordIOError, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return recordLockBusy, nil
		}
		return recordIOError, err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	active := filepath.Join(dataDir, eventFile)
	var cur int64
	if st, err := os.Stat(active); err == nil {
		cur = st.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return recordIOError, err
	}
	if cur+int64(len(line)) > eventMaxBytes {
		if _, err := os.Stat(active); err == nil {
			if err := os.Rename(active, active+".1"); err != nil {
				return recordIOError, err
			}
			_ = os.Chmod(active+".1", 0o600)
		}
	}
	f, err := os.OpenFile(active, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return recordIOError, err
	}
	defer f.Close()
	if err := os.Chmod(active, 0o600); err != nil {
		return recordIOError, err
	}
	if _, err := f.Write(line); err != nil {
		return recordIOError, err
	}
	return recordedOK, nil
}
