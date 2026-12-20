package hook

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	spoolCapBytes = 64 * 1024 * 1024
	spoolName     = "hook-spool.jsonl"
	spoolClaim    = "hook-spool.jsonl.claim"
	spoolReplay   = "hook-spool.jsonl.replaying"
	spoolDropped  = "hook-spool.dropped"
	spoolTrim     = "hook-spool.jsonl.trim"
)

func spoolTo(dataDir, botID string, body map[string]any) {
	dir := filepath.Join(dataDir, "bots", botID)
	if err := createPrivateDir(dir); err != nil {
		logLineIn(dataDir, botID, "spool mkdir failed: "+err.Error())
		return
	}
	line, err := encodeJSON(body)
	if err != nil {
		logLineIn(dataDir, botID, "spool encode failed: "+err.Error())
		return
	}
	lock, err := lockSpoolDir(dir)
	if err != nil {
		logLineIn(dataDir, botID, "spool lock failed: "+err.Error())
	} else {
		defer lock.Close()
	}
	enforceSpoolCap(dataDir, botID, dir, int64(len(line))+1)
	f, err := appendPrivate(filepath.Join(dir, spoolName))
	if err != nil {
		logLineIn(dataDir, botID, "spool open failed: "+err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write([]byte(line + "\n")); err != nil {
		logLineIn(dataDir, botID, "spool write failed: "+err.Error())
	}
}

func lockSpoolDir(dir string) (*os.File, error) {
	f, err := appendPrivate(filepath.Join(dir, "hook-spool.lock"))
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func enforceSpoolCap(dataDir, botID, dir string, incoming int64) {
	size := func(name string) int64 { return fileSize(filepath.Join(dir, name)) }
	total := size(spoolReplay) + size(spoolClaim) + size(spoolName)
	for _, name := range []string{spoolReplay, spoolClaim} {
		if total+incoming <= spoolCapBytes {
			return
		}
		n := size(name)
		if n == 0 {
			continue
		}
		path := filepath.Join(dir, name)
		records, _ := recordsIn(path, 0, n)
		if err := os.Remove(path); err != nil {
			logLineIn(dataDir, botID, fmt.Sprintf("spool over cap; dropping %s failed: %v", name, err))
			continue
		}
		total -= n
		recordDrop(dataDir, botID, dir, name, n, records)
	}
	if total+incoming <= spoolCapBytes {
		return
	}
	dropped, records, err := trimFront(dir, spoolCapBytes/2)
	switch {
	case err != nil:
		logLineIn(dataDir, botID, fmt.Sprintf("spool over cap; trimming %s failed: %v", spoolName, err))
	case dropped == 0:
	default:
		recordDrop(dataDir, botID, dir, spoolName, dropped, records)
	}
}

func trimFront(dir string, keep int64) (int64, int64, error) {
	active := filepath.Join(dir, spoolName)
	src, err := os.Open(active)
	if err != nil {
		return 0, 0, err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return 0, 0, err
	}
	length := st.Size()
	if length <= keep {
		return 0, 0, nil
	}
	at := length - keep
	if _, err := src.Seek(at, io.SeekStart); err != nil {
		return 0, 0, err
	}
	buf := make([]byte, 64*1024)
	var cut int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
				cut = at + int64(i) + 1
				break
			}
			at += int64(n)
			continue
		}
		if errors.Is(rerr, io.EOF) {
			cut = length
			break
		}
		if rerr != nil {
			return 0, 0, rerr
		}
	}
	records, err := recordsIn(active, 0, cut)
	if err != nil {
		return 0, 0, err
	}
	tmp := filepath.Join(dir, spoolTrim)
	out, err := createPrivateTruncate(tmp)
	if err != nil {
		return 0, 0, err
	}
	if _, err := src.Seek(cut, io.SeekStart); err != nil {
		out.Close()
		return 0, 0, err
	}
	if _, err := io.Copy(out, io.LimitReader(src, length-cut)); err != nil {
		out.Close()
		return 0, 0, err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return 0, 0, err
	}
	if err := out.Close(); err != nil {
		return 0, 0, err
	}
	if err := src.Close(); err != nil {
		return 0, 0, err
	}
	if err := os.Rename(tmp, active); err != nil {
		return 0, 0, err
	}
	return cut, records, nil
}

func recordsIn(path string, from, to int64) (int64, error) {
	if to <= from {
		return 0, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return 0, err
	}
	left := to - from
	buf := make([]byte, 64*1024)
	var n int64
	last := byte('\n')
	for left > 0 {
		want := min(left, int64(len(buf)))
		k, rerr := f.Read(buf[:want])
		if k == 0 {
			if errors.Is(rerr, io.EOF) || rerr == nil {
				break
			}
			return n, rerr
		}
		n += int64(bytes.Count(buf[:k], []byte{'\n'}))
		last = buf[k-1]
		left -= int64(k)
	}
	if last != '\n' {
		n++
	}
	return n, nil
}

func recordDrop(dataDir, botID, dir, what string, dropped, records int64) {
	total := bumpDropped(dir, records)
	logLineIn(dataDir, botID, fmt.Sprintf("warn spool over cap: dropped %s (%d bytes, %d records); dropped records so far: %d", what, dropped, records, total))
}

func bumpDropped(dir string, add int64) int64 {
	path := filepath.Join(dir, spoolDropped)
	var before int64
	if b, err := os.ReadFile(path); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
			before = n
		}
	}
	total := before + add
	_ = replacePrivate(path, fmt.Sprintf("%d\n", total))
	return total
}

func replacePrivate(path, content string) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
