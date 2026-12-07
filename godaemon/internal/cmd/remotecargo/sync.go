package remotecargo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const syncRetryPause = 1500 * time.Millisecond

const (
	syncAttempts     = 3
	manifestMissing  = 44
	rsyncVanished    = 24
	rsyncPartialFail = 23
)

func sourceChangedDuringSync(code int, stderr string) bool {
	switch code {
	case rsyncVanished:
		return true
	case rsyncPartialFail:
		return strings.Contains(stderr, "No such file or directory") || strings.Contains(stderr, "vanished")
	}
	return false
}

func remoteManifestPath(dir string) string {
	return strings.TrimRight(dir, "/") + ".source-manifest"
}

func rsyncDestination(r remoteCfg, dir string) string {
	d := strings.TrimRight(dir, "/")
	if r.isLocal() {
		return d + "/"
	}
	host := r.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return r.User + "@" + host + ":" + d + "/"
}

func rsyncRsh(r remoteCfg, hasPassword, askpass bool) string {
	batch := "BatchMode=yes"
	if hasPassword {
		batch = "BatchMode=no"
	}
	ssh := fmt.Sprintf("ssh -p %d %s -o StrictHostKeyChecking=accept-new -o %s", r.SSHPort, strings.Join(sshLivenessOpts, " "), batch)
	if askpass {
		ssh += " -o NumberOfPasswordPrompts=1"
	}
	if r.IdentityFile != "" {
		ssh += " -i " + shQuote(r.IdentityFile) + " -o IdentitiesOnly=yes"
	}
	return ssh
}

func rsyncCommand(e execEnv, r remoteCfg, exclusions []string, source, dest string) command {
	c := command{Name: e.rsync}
	var args []string
	switch e.auth.Mode {
	case passwordNone:
	case passwordSshpass:
		c.Name = "sshpass"
		args = append(args, "-e", "rsync")
		c.Env = append(os.Environ(), "SSHPASS="+e.auth.Password)
	case passwordAskpass:
		c.Env = append(os.Environ(), "AM_SSH_PASSWORD="+e.auth.Password, "SSH_ASKPASS="+e.auth.AskpassHelper, "SSH_ASKPASS_REQUIRE=force")
	}
	if r.isLocal() {
		args = append(args, "-a", "--delete")
	} else {
		args = append(args, "-az", "--delete")
	}
	args = append(args, rsyncCacheFlags...)
	args = append(args, "--quiet")
	for _, ex := range exclusions {
		args = append(args, "--exclude", ex)
	}
	if !r.isLocal() {
		args = append(args, "-e", rsyncRsh(r, e.auth.Mode != passwordNone, e.auth.Mode == passwordAskpass))
	}
	c.Args = append(args, source, dest)
	return c
}

func readRemoteManifest(e execEnv, r remoteCfg, dir string) (*sourceManifest, error) {
	path := remoteManifestPath(dir)
	script := "set -eu\nlease_dir=" + shQuote(dir) + "\n[ ! -L \"$lease_dir\" ] || exit 2\n[ -e \"$lease_dir\" ] || exit 44\n[ -d \"$lease_dir\" ] || exit 2\nroot=$(cd -P -- \"$lease_dir\" && pwd) || exit 2\n[ \"$root\" = \"$lease_dir\" ] || exit 2\ncd -- \"$root\"\n" +
		touchSetup + "if ! validate_target_cache_paths; then invalidate_target_fingerprints; fi\n" +
		"if [ -f " + shQuote(path) + " ]; then cat " + shQuote(path) + "; else exit 44; fi"
	code, out, errb, err := hostScriptOutput(e, r, script, "read remote Cargo source manifest")
	if err != nil {
		return nil, err
	}
	if code == manifestMissing {
		return nil, nil
	}
	if code != 0 {
		return nil, fmt.Errorf("read remote Cargo source manifest failed with exit %d: %s", code, strings.TrimSpace(string(errb)))
	}
	m, ok := decodeSourceManifest(out)
	if !ok {
		return nil, nil
	}
	return &m, nil
}

func writeRemoteManifest(e execEnv, r remoteCfg, dir string, manifest []byte) error {
	path := remoteManifestPath(dir)
	tmp := path + ".tmp-" + strconv.Itoa(os.Getpid())
	script := "umask 077; tmp=" + shQuote(tmp) + "; trap 'rm -f \"$tmp\"' EXIT; cat > \"$tmp\" && mv -f \"$tmp\" " + shQuote(path)
	cmd, err := hostShell(r, e.auth, script)
	if err != nil {
		return err
	}
	code, err := runProc(e.starter, cmd, runSpec{stdin: bytes.NewReader(manifest), stdout: e.out(), stderr: e.errw(), stop: e.stop})
	if err != nil {
		return fmt.Errorf("write remote Cargo source manifest: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("write remote Cargo source manifest failed with exit %d", code)
	}
	return nil
}

const safeRemoveFunc = `safe_remove() {
  rel=$1; depth=$2
  case "$rel" in ''|/*|../*|*/../*|*/..|.|./*) return 2 ;; esac
  parent=${rel%/*}; if [ "$parent" = "$rel" ]; then parent=; fi
  if [ -n "$parent" ]; then
    oldifs=$IFS; IFS=/; set -- $parent; IFS=$oldifs
    cursor=$root
    for component do
      cursor=$cursor/$component
      if [ -L "$cursor" ]; then echo 'agents-manager: refusing remote exclusion under a symlink ancestor' >&2; return 1; fi
      [ -d "$cursor" ] || return 0
    done
  fi
  target=$root/$rel
  case "$target" in "$root"/*) ;; *) return 2 ;; esac
  find -P . -mindepth "$depth" -maxdepth "$depth" -path "./$rel" -prune -execdir rm -rf -- '{}' +
}
`

func pruneRemoteExclusions(e execEnv, r remoteCfg, dir string, exclusions []string) error {
	var paths []string
	for _, p := range exclusions[len(baseRsyncExcludes):] {
		if !slices.Contains(implicitRsyncExcludes, p) {
			paths = append(paths, strings.TrimLeft(p, "/"))
		}
	}
	if len(paths) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString(leaseScriptHeader(dir))
	b.WriteString(safeRemoveFunc)
	for _, p := range paths {
		fmt.Fprintf(&b, "safe_remove %s %d\n", shQuote(p), len(strings.Split(p, "/")))
	}
	code, err := hostScriptStatus(e, r, b.String(), "remove explicitly excluded remote Cargo inputs")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("remove explicitly excluded remote Cargo inputs failed with exit %d", code)
	}
	return nil
}

func waitSyncRetry(e execEnv, attempt int) error {
	fmt.Fprintf(e.errw(), "agents-manager: 來源樹在同步時被改動（多半是別的 bot 正在 build web），%dms 後重新同步（第 %d 次，共 %d 次）\n", e.pause.Milliseconds(), attempt+1, syncAttempts)
	return pauseWithStop(e.pause, e.stop)
}

func syncSource(e execEnv, r remoteCfg, cwd, dir string) error {
	if e.rsync == "" {
		return errNoRsync
	}
	if !r.isLocal() {
		if err := checkIdentity(r); err != nil {
			return err
		}
	}
	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	source := strings.TrimRight(root, "/") + "/"
	dest := rsyncDestination(r, dir)
	previous, err := readRemoteManifest(e, r, dir)
	if err != nil {
		return err
	}
	for attempt := 1; attempt <= syncAttempts; attempt++ {
		last := attempt == syncAttempts
		exclusions, err := rsyncExclusions(root)
		if err != nil {
			return err
		}
		before, err := scanSourceManifest(root, exclusions)
		if err != nil {
			return err
		}
		if err := pruneRemoteExclusions(e, r, dir, exclusions); err != nil {
			return err
		}
		var errb bytes.Buffer
		code, err := runProc(e.starter, rsyncCommand(e, r, exclusions, source, dest), runSpec{stdout: e.out(), stderr: io.MultiWriter(e.errw(), &errb), stop: e.stop})
		if err != nil {
			return fmt.Errorf("rsync source: %w", err)
		}
		stderr := errb.String()
		if code != 0 {
			if !sourceChangedDuringSync(code, stderr) {
				return fmt.Errorf("rsync failed with exit %d", code)
			}
			if last {
				return fmt.Errorf("rsync failed with exit %d: 來源樹在同步時一直被改動（多半是別的 bot 正在 build web，換掉了 web/dist），重試 %d 次仍失敗；等它 build 完再跑", code, syncAttempts)
			}
			if err := waitSyncRetry(e, attempt); err != nil {
				return err
			}
			continue
		}

		currentExclusions, err := rsyncExclusions(root)
		if err != nil {
			return err
		}
		after, err := scanSourceManifest(root, currentExclusions)
		if err != nil {
			return err
		}
		if !before.equal(after) {
			if last {
				return fmt.Errorf("來源樹在同步期間持續變動，重試 %d 次仍無法得到一致快照", syncAttempts)
			}
			if err := waitSyncRetry(e, attempt); err != nil {
				return err
			}
			continue
		}

		inv := sourceInvalidationReport(root, previous, after)
		if d := inv.diagnostic(); d != "" {
			fmt.Fprintln(e.errw(), d)
		}
		switch inv.action {
		case invalidationFiles:
			if err := touchRemoteFiles(e, r, dir, inv.files()); err != nil {
				return err
			}
		case invalidationWorkspace:
			if err := touchRemoteWorkspace(e, r, dir); err != nil {
				return err
			}
		case invalidationUnchanged:
		}

		verifiedExclusions, err := rsyncExclusions(root)
		if err != nil {
			return err
		}
		verified, err := scanSourceManifest(root, verifiedExclusions)
		if err != nil {
			return err
		}
		if !after.equal(verified) {
			if last {
				return fmt.Errorf("來源樹在同步期間持續變動，重試 %d 次仍無法提交一致快照", syncAttempts)
			}
			if err := waitSyncRetry(e, attempt); err != nil {
				return err
			}
			continue
		}
		return writeRemoteManifest(e, r, dir, verified.encode())
	}
	return errors.New("the loop always returns or bails on the last attempt")
}
