package remotecargo

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var localEnvKeep = []string{"USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "CARGO_HOME", "RUSTUP_HOME"}

const localPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func localShell(script string) (command, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return command{}, errors.New("本機執行器要 $HOME（remote_root 相對於它）")
	}
	env := []string{}
	for _, k := range localEnvKeep {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "HOME="+home, "PATH="+localPath)
	return command{Name: "sh", Args: []string{"-c", script}, Env: env, Dir: home, NewGroup: true}, nil
}

func localMaxLoad(r remoteCfg, checkMaxLoad string) float64 {
	if r.MaxLoad > 0 {
		return r.MaxLoad
	}
	if v, err := strconv.ParseFloat(strings.TrimSpace(checkMaxLoad), 64); err == nil && v > 0 {
		return v
	}
	return float64(runtime.NumCPU()) * 1.25
}

type busyWait struct {
	index   int
	waiters int
}

func queueOrder(busy []busyWait) []int {
	sorted := append([]busyWait(nil), busy...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && (sorted[j].waiters < sorted[j-1].waiters || (sorted[j].waiters == sorted[j-1].waiters && sorted[j].index < sorted[j-1].index)); j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	out := make([]int, len(sorted))
	for i, b := range sorted {
		out[i] = b.index
	}
	return out
}

type waitLimits struct {
	shared uint64
	queue  uint64
}

func (h hostEnv) admission(r remoteCfg) admission {
	a := defaultAdmission(r)
	if h.waits != nil {
		a.SharedWaitSecs = h.waits.shared
		a.QueueWaitSecs = h.waits.queue
	}
	return a
}

type hostEnv struct {
	waits        *waitLimits
	starter      starter
	dataDir      string
	stderr       io.Writer
	auth         func(remoteCfg) (sshAuth, error)
	describe     func(remoteCfg) string
	checkMaxLoad string
}

func (h hostEnv) sshAuth(r remoteCfg) (sshAuth, error) {
	if h.auth == nil {
		return sshAuth{}, nil
	}
	return h.auth(r)
}

func (h hostEnv) describeAuth(r remoteCfg) string {
	if h.describe == nil {
		return "ssh 預設的金鑰／agent"
	}
	return h.describe(r)
}

func (h hostEnv) note(r remoteCfg, reachable bool, reason string) {
	if h.dataDir == "" {
		return
	}
	rec := health{Reachable: reachable, CheckedAt: nowTimestamp(), Target: r.targetLabel()}
	if reason != "" {
		rec.Reason = &reason
	}
	if err := recordHealth(h.dataDir, rec); err != nil {
		h.say("agents-manager: 記不下外部編譯主機的連線結論（%v）", err)
	}
}

func (h hostEnv) say(format string, args ...any) {
	if h.stderr != nil {
		fmt.Fprintf(h.stderr, format+"\n", args...)
	}
}

func tryAdmission(r remoteCfg, checkMaxLoad string) admission {
	a := defaultAdmission(r)
	a.Try = true
	a.SharedWaitSecs = 0
	a.QueueWaitSecs = 0
	if r.isLocal() {
		a.MaxLoad = localMaxLoad(r, checkMaxLoad)
	}
	return a
}

func openLease(h hostEnv, r remoteCfg, cwd string, adm admission, ctl *deadline) (*lease, error) {
	root := strings.TrimSuffix(strings.TrimSpace(r.RemoteRoot), "/")
	if root == "" {
		root = defaultRemote().RemoteRoot
	}
	hash := cacheHash(h.starter, cwd)
	job := fmt.Sprintf("job-%d-%d", os.Getpid(), time.Now().UnixMilli())
	token := newLeaseToken()
	auth, err := h.sshAuth(r)
	if err != nil {
		return nil, err
	}
	cmd, err := hostShell(r, auth, guardScript(root, hash, job, token, adm))
	if err != nil {
		return nil, err
	}
	l, err := startLease(h.starter, cmd, token, ctl.stop, h.stderrOrDiscard())
	var qf queueFullError
	if errors.As(err, &qf) {
		qf.Host = r.Host
		return nil, qf
	}
	return l, err
}

func queueFullNoted(h hostEnv, r remoteCfg, err error) error {
	var qf queueFullError
	if errors.As(err, &qf) {
		if qf.Host == "" {
			qf.Host = r.Host
		}
		h.note(r, true, "")
		return qf
	}
	return err
}

func isUnreachable(err error) bool {
	var u unreachableError
	return errors.As(err, &u)
}

func isBusy(err error) (busyError, bool) {
	var b busyError
	ok := errors.As(err, &b)
	return b, ok
}

func unreachableNote(r remoteCfg, auth, why, then string) string {
	return fmt.Sprintf("agents-manager: ⚠️ 連不上外部編譯主機 %s，%s\nagents-manager:    %s；這次的登入方式是%s", r.targetLabel(), then, why, auth)
}

func acquire(h hostEnv, hosts []remoteCfg, root string, ctl *deadline) (int, *lease, error) {
	var lastUnreachable error
	unreachable := func(i int, err error, more bool) {
		r := hosts[i]
		then := "這次 cargo 改在本機跑（要排本機名額）"
		if more {
			then = "改試下一台"
		}
		h.say("%s", unreachableNote(r, h.describeAuth(r), err.Error(), then))
		h.note(r, false, err.Error())
		lastUnreachable = err
	}
	if len(hosts) == 1 {
		l, err := openLease(h, hosts[0], root, h.admission(hosts[0]), ctl)
		if err == nil {
			return 0, l, nil
		}
		if isUnreachable(err) {
			unreachable(0, err, false)
			return 0, nil, lastUnreachable
		}
		return 0, nil, queueFullNoted(h, hosts[0], err)
	}
	var busy []busyWait
	for i, r := range hosts {
		l, err := openLease(h, r, root, tryAdmission(r, h.checkMaxLoad), ctl)
		if err == nil {
			h.say("agents-manager: 建置主機 %s 有空槽，這次在那裡編", r.targetLabel())
			return i, l, nil
		}
		if b, ok := isBusy(err); ok {
			h.note(r, true, "")
			busy = append(busy, busyWait{index: i, waiters: b.Waiters})
			continue
		}
		if isUnreachable(err) {
			unreachable(i, err, i+1 < len(hosts))
			continue
		}
		return 0, nil, err
	}
	order := queueOrder(busy)
	for n, i := range order {
		r := hosts[i]
		waiters := 0
		for _, b := range busy {
			if b.index == i {
				waiters = b.waiters
			}
		}
		h.say("agents-manager: 建置主機都滿了，排 %s（前面約 %d 個在等）", r.targetLabel(), waiters)
		l, err := openLease(h, r, root, h.admission(r), ctl)
		if err == nil {
			return i, l, nil
		}
		if isUnreachable(err) {
			unreachable(i, err, n+1 < len(order))
			continue
		}
		return 0, nil, queueFullNoted(h, r, err)
	}
	if lastUnreachable != nil {
		return 0, nil, lastUnreachable
	}
	return 0, nil, unreachableError{Why: "沒有連得上的建置主機"}
}

func (h hostEnv) stderrOrDiscard() io.Writer {
	if h.stderr == nil {
		return io.Discard
	}
	return h.stderr
}

func newLeaseToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func fnv1a64(s string) uint64 {
	h := uint64(0xcbf29ce484222325)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 0x100000001b3
	}
	return h
}

func cacheIdentityPath(s starter, cwd string) string {
	canon, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		canon = cwd
	}
	code, out, _, err := runOutput(s, command{Name: "git", Args: []string{"rev-parse", "--git-common-dir"}, Dir: canon})
	if err != nil || code != 0 {
		return canon
	}
	p := strings.TrimSpace(string(out))
	if p == "" {
		return canon
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(canon, p)
	}
	if c, err := filepath.EvalSymlinks(p); err == nil {
		return c
	}
	return canon
}

func cacheHash(s starter, cwd string) string {
	return fmt.Sprintf("%016x", fnv1a64(cacheIdentityPath(s, cwd)))
}

func runOutput(s starter, c command) (int, []byte, []byte, error) {
	var out, errb bytes.Buffer
	code, err := runProc(s, c, runSpec{stdout: &out, stderr: &errb})
	return code, out.Bytes(), errb.Bytes(), err
}
