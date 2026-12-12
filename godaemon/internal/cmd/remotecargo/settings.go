package remotecargo

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	ProbeTimeout   time.Duration = probeTimeout
	InstallTimeout time.Duration = installTimeout
	ProbeScript                  = probeSh
	InstallScript                = installSh
	AskpassScript                = askpassScript

	PasswordFileName = passwordFileName

	PasswordModeScript = `if command -v sshpass >/dev/null 2>&1; then echo sshpass; else ssh -V 2>&1; fi`
)

type PasswordMode = passwordMode

const (
	PasswordNone    = passwordNone
	PasswordSshpass = passwordSshpass
	PasswordAskpass = passwordAskpass
)

type ProbeResult = probeResult

type InstallResult = installResult

func ParseProbe(stdout string) ProbeResult { return parseProbe(stdout) }

func ParseInstall(stdout string) InstallResult { return parseInstall(stdout) }

func ValidateTarget(host, user, root string) error { return validateTarget(host, user, root) }

func AskpassPath(dataDir string) string { return filepath.Join(dataDir, askpassFileName) }

func TargetOf(c config.BuildRemoteCfg) BuildTarget {
	r := remoteCfg{
		Host: c.Host, User: c.User, SSHPort: defaultRemote().SSHPort, RemoteRoot: c.RemoteRoot,
		IdentityFile: c.IdentityFile, PasswordID: c.PasswordID,
	}
	if c.SSHPort != nil {
		r.SSHPort = *c.SSHPort
	}
	return BuildTarget{r: r}
}

func (t BuildTarget) SSHPort() uint16 { return t.r.SSHPort }

func (t BuildTarget) IdentityFile() string { return t.r.IdentityFile }

func (t BuildTarget) PasswordFile(dataDir string) (string, bool, error) {
	return passwordPath(dataDir, t.r)
}

func (t BuildTarget) Secret(dataDir string, read func(string) ([]byte, error)) (string, bool, error) {
	return readSecretWith(dataDir, t.r, read)
}

func (t BuildTarget) IdentityMissing() error { return identityMissing(t.r) }

func ParsePasswordMode(out string) (PasswordMode, error) {
	if strings.TrimSpace(out) == "sshpass" {
		return passwordSshpass, nil
	}
	if _, rest, ok := strings.Cut(out, "OpenSSH_"); ok && openSSHAtLeast84(rest) {
		return passwordAskpass, nil
	}
	return passwordNone, errNoPasswordMode
}

func (t BuildTarget) ShellLine(script string, mode PasswordMode, askpass string) (string, error) {
	if t.r.isLocal() {
		c, err := localShell(script)
		if err != nil {
			return "", err
		}
		return "cd " + shQuote(c.Dir) + " && exec env -i " + quoteWords(c.Env) + " " + quoteWords(append([]string{c.Name}, c.Args...)), nil
	}
	c := sshCommand(t.r, sshAuth{Mode: mode, AskpassHelper: askpass})
	run := "exec " + quoteWords(append([]string{c.Name}, append(c.Args, loginShellArg(script))...)) + " </dev/null"
	switch mode {
	case passwordSshpass:
		return "SSHPASS=$(cat) && export SSHPASS && " + run, nil
	case passwordAskpass:
		return "AM_SSH_PASSWORD=$(cat) && SSH_ASKPASS=" + shQuote(askpass) + " && SSH_ASKPASS_REQUIRE=force && export AM_SSH_PASSWORD SSH_ASKPASS SSH_ASKPASS_REQUIRE && " + run, nil
	case passwordNone:
	}
	return run, nil
}

func quoteWords(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shQuote(w)
	}
	return strings.Join(quoted, " ")
}
