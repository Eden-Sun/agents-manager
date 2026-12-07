package remotecargo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const exitTimeout = 124

type offloadEnv struct {
	host           hostEnv
	rsync          string
	pause          time.Duration
	stdout         io.Writer
	stderr         io.Writer
	testThreadsEnv string
	bot            string
}

func sourceRoot(cwd string) (string, string) {
	canon, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		canon = cwd
	}
	var pkg, root string
	for dir := canon; ; dir = filepath.Dir(dir) {
		raw, err := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
		if err == nil {
			if pkg == "" {
				pkg = dir
			}
			var doc map[string]any
			if _, derr := toml.Decode(string(raw), &doc); derr == nil {
				if _, ok := doc["workspace"]; ok {
					root = dir
					break
				}
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if root == "" {
		root = pkg
	}
	if root == "" {
		root = canon
	}
	sub, err := filepath.Rel(root, canon)
	if err != nil || sub == "." {
		return root, ""
	}
	return root, sub
}

func pickTestThreads(caller string, configured int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(caller)); err == nil && n > 0 {
		return n
	}
	return configured
}

func limitText(secs uint64) string {
	if secs%60 == 0 {
		return fmt.Sprintf("%d 分鐘", secs/60)
	}
	return fmt.Sprintf("%d 秒", secs)
}

var errBlazePending = errors.New("remote Blaze 尚未移植（go-p1 B3b 第 5 段）")

func runRemote(e offloadEnv, r remoteCfg, l *lease, sub string, args []string, engine Engine, stop stopFunc) (int, error) {
	if engine == EngineBlaze {
		return 0, errBlazePending
	}
	threads := pickTestThreads(e.testThreadsEnv, r.TestThreads)
	script := cargoRunScript(l.hs.Dir, sub, l.token, r.CargoJobs, threads, args)
	auth, err := e.host.sshAuth(r)
	if err != nil {
		return 0, err
	}
	cmd, err := hostShell(r, auth, script)
	if err != nil {
		return 0, err
	}
	code, err := runProc(e.host.starter, cmd, runSpec{stdout: e.stdout, stderr: e.stderr, stop: stop})
	if err != nil {
		return 0, fmt.Errorf("remote cargo: %w", err)
	}
	if code < 0 {
		return 1, nil
	}
	return code, nil
}

func (e offloadEnv) syncEnv(r remoteCfg) (execEnv, error) {
	auth, err := e.host.sshAuth(r)
	if err != nil {
		return execEnv{}, err
	}
	return execEnv{starter: e.host.starter, auth: auth, rsync: e.rsync, stdout: e.stdout, stderr: e.stderr, stop: nil, pause: e.pause}, nil
}

func (e offloadEnv) emit(call, host, outcome string, shared, slot *uint64) {
	if e.host.dataDir == "" {
		return
	}
	var bot *string
	if e.bot != "" {
		bot = &e.bot
	}
	recordEvent(e.stderr, e.host.dataDir, remoteEvent{
		Ts: nowTimestamp(), CallID: call, BotID: bot, Host: host, Phase: "final", Outcome: outcome,
		SharedWait: shared, SlotWait: slot,
	})
}

func outcomeOf(l *lease) string {
	switch l.obs.Outcome {
	case "shared", "isolated":
		return l.obs.Outcome
	}
	if i := strings.LastIndexByte(l.hs.Dir, '/'); i >= 0 && isSharedLeaf(l.hs.Dir[i+1:]) {
		return "shared"
	}
	return "isolated"
}

func offloadOnce(e offloadEnv, run *runGuard, hosts []remoteCfg, cwd string, args []string, ctl *deadline, call string, engine Engine) (int, int, error) {
	root, sub := sourceRoot(cwd)
	i, l, err := acquire(e.host, hosts, root, ctl)
	if err != nil {
		return i, 0, err
	}
	remote := hosts[i]
	run.runningOn(remote.targetLabel())
	finished := false
	defer func() {
		if !finished {
			_, _ = l.finish()
		}
	}()
	e.emit(call, remote.Host, outcomeOf(l), l.obs.SharedWaitSec, l.obs.SlotWaitSec)
	ctl.arm()
	l.collect(selectGC(l.hs, gcPolicyFromCfg(remote)))
	se, err := e.syncEnv(remote)
	if err != nil {
		return i, 0, err
	}
	se.stop = ctl.stop
	if err := syncSource(se, remote, root, l.hs.Dir); err != nil {
		return i, 0, err
	}
	code, err := runRemote(e, remote, l, sub, args, engine, ctl.stop)
	if err != nil {
		return i, 0, err
	}
	_, _ = l.finish()
	finished = true
	return i, code, nil
}

func runOffload(e offloadEnv, hosts []remoteCfg, cwd string, args []string, ctl *deadline, call string, engine Engine) int {
	if msg, ok := ensureEngineEnabled(engine, args); !ok {
		fmt.Fprintf(e.stderr, "agents-manager: %s\n", msg)
		return exitEngineNotEnabled
	}
	run := startRun(e.stderr, e.host.dataDir, call, args)
	defer run.close()
	used, code, err := offloadOnce(e, run, hosts, cwd, args, ctl, call, engine)
	if sig, ok := ctl.interrupted(); ok {
		fmt.Fprintf(e.stderr, "agents-manager: 收到訊號 %d，已中止遠端編譯（遠端那一整組行程已收掉、目錄與鎖已還回）\n", sig)
		return 128 + sig
	}
	remote := hosts[used]
	if err == nil {
		e.host.note(remote, true, "")
		return code
	}
	var u unreachableError
	if errors.As(err, &u) {
		return exitRunLocally
	}
	var qf queueFullError
	if errors.As(err, &qf) {
		e.emit(call, qf.Host, "local_fallback", qf.Obs.SharedWaitSec, qf.Obs.SlotWaitSec)
		return exitRunLocally
	}
	var st stopped
	if errors.As(err, &st) && st.timedOut {
		fmt.Fprintf(e.stderr, "agents-manager: 遠端編譯超過 %s 上限，已中止（遠端那一整組行程已收掉、目錄與鎖已還回；可調 [build.remote] timeout_secs，0＝不設上限）。這次不會退回本機重跑\n", limitText(uint64(remote.TimeoutSecs)))
		return exitTimeout
	}
	fmt.Fprintf(e.stderr, "agents-manager: remote Cargo failed: %v\n", err)
	return 126
}
