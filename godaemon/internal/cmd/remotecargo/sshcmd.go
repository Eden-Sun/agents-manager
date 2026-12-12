package remotecargo

import (
	"fmt"
	"os"
	"strconv"
)

type passwordMode int

const (
	passwordNone passwordMode = iota
	passwordSshpass
	passwordAskpass
)

type sshAuth struct {
	Mode          passwordMode
	Password      string
	AskpassHelper string
}

var sshLivenessOpts = []string{"-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}

func checkIdentity(r remoteCfg) error {
	if r.IdentityFile == "" {
		return nil
	}
	if _, err := os.Stat(r.IdentityFile); err != nil {
		return identityMissing(r)
	}
	return nil
}

func identityMissing(r remoteCfg) error {
	return fmt.Errorf("[build.remote] identity_file 找不到：%s", r.IdentityFile)
}

func sshCommand(r remoteCfg, a sshAuth) command {
	c := command{Name: "ssh"}
	var args []string
	switch a.Mode {
	case passwordSshpass:
		c.Name = "sshpass"
		args = append(args, "-e", "ssh")
		c.Env = append(os.Environ(), "SSHPASS="+a.Password)
	case passwordAskpass:
		c.Env = append(os.Environ(), "AM_SSH_PASSWORD="+a.Password, "SSH_ASKPASS="+a.AskpassHelper, "SSH_ASKPASS_REQUIRE=force")
		args = append(args, "-o", "NumberOfPasswordPrompts=1")
	case passwordNone:
	}
	batch := "BatchMode=yes"
	if a.Mode != passwordNone {
		batch = "BatchMode=no"
	}
	args = append(args, "-p", strconv.Itoa(int(r.SSHPort)))
	args = append(args, sshLivenessOpts...)
	args = append(args, "-o", "StrictHostKeyChecking=accept-new", "-o", batch)
	if r.IdentityFile != "" {
		args = append(args, "-i", r.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	args = append(args, r.User+"@"+r.Host)
	c.Args = args
	return c
}

func hostShellCommand(r remoteCfg, a sshAuth, script string) (command, error) {
	if err := checkIdentity(r); err != nil {
		return command{}, err
	}
	c := sshCommand(r, a)
	c.Args = append(c.Args, loginShellArg(script))
	return c, nil
}
