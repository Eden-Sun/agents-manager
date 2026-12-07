package remotecargo

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	runsDir       = "remote-cargo-runs"
	runPurposeMax = 200
)

type remoteRun struct {
	CallID  string  `json:"call_id"`
	BotID   *string `json:"bot_id"`
	Purpose string  `json:"purpose"`
	Since   string  `json:"since"`
	Target  *string `json:"target"`
}

type runGuard struct {
	file *os.File
	path string
	run  remoteRun
}

func flockNB(f *os.File, op int) bool {
	return syscall.Flock(int(f.Fd()), op|syscall.LOCK_NB) == nil
}

func isAlnumOnly(s string) bool {
	return s != "" && allBytes(s, func(c byte) bool { return isAlnum(c) })
}

func startRun(w io.Writer, dataDir, callID string, args []string) *runGuard {
	if dataDir == "" || !isAlnumOnly(callID) {
		return nil
	}
	dir := filepath.Join(dataDir, runsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	tmp := filepath.Join(dir, callID+".tmp")
	path := filepath.Join(dir, callID+".json")
	f, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil
	}
	if !flockNB(f, syscall.LOCK_EX) {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil
	}
	purpose := []rune(strings.Join(args, " "))
	if len(purpose) > runPurposeMax {
		purpose = purpose[:runPurposeMax]
	}
	var bot *string
	if v := os.Getenv("AM_BOT_ID"); v != "" {
		bot = &v
	}
	g := &runGuard{file: f, path: path, run: remoteRun{CallID: callID, BotID: bot, Purpose: string(purpose), Since: nowTimestamp()}}
	g.write()
	if err := os.Rename(tmp, path); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		fmt.Fprintf(w, "agents-manager: 登錄 remote-cargo 呼叫失敗（%v），略過（不影響編譯）\n", err)
		return nil
	}
	return g
}

func (g *runGuard) runningOn(target string) {
	if g == nil {
		return
	}
	g.run.Target = &target
	g.write()
}

func (g *runGuard) write() {
	body, err := json.Marshal(g.run)
	if err != nil {
		return
	}
	if _, err := g.file.WriteAt(body, 0); err == nil {
		_ = g.file.Truncate(int64(len(body)))
	}
}

func (g *runGuard) close() {
	if g == nil {
		return
	}
	_ = os.Remove(g.path)
	_ = syscall.Flock(int(g.file.Fd()), syscall.LOCK_UN)
	_ = g.file.Close()
}

func listRuns(dataDir string) []remoteRun {
	entries, err := os.ReadDir(filepath.Join(dataDir, runsDir))
	if err != nil {
		return nil
	}
	var out []remoteRun
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dataDir, runsDir, e.Name())
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		if flockNB(f, syscall.LOCK_SH) {
			_ = f.Close()
			_ = os.Remove(path)
			continue
		}
		raw, err := io.ReadAll(f)
		_ = f.Close()
		var r remoteRun
		if err == nil && json.Unmarshal(raw, &r) == nil {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b remoteRun) int {
		if c := strings.Compare(a.Since, b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.CallID, b.CallID)
	})
	return out
}
