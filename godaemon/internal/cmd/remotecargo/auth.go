package remotecargo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	passwordFileName = "remote-cargo-password"
	askpassFileName  = "remote-cargo-askpass.sh"
	askpassScript    = "#!/bin/sh\n# agents-manager: ssh/rsync 問密碼時回答它；密碼只從環境變數來。\nprintf '%s\\n' \"$AM_SSH_PASSWORD\"\n"
)

func isLowerHex16(s string) bool {
	return len(s) == 16 && allBytes(s, isHexLower)
}

func passwordPath(dataDir string, r remoteCfg) (string, bool, error) {
	if r.PasswordID == nil {
		return filepath.Join(dataDir, passwordFileName), true, nil
	}
	id := *r.PasswordID
	switch {
	case id == "":
		return "", false, nil
	case isLowerHex16(id):
		return filepath.Join(dataDir, passwordFileName+"."+id), true, nil
	}
	return "", false, fmt.Errorf("[build.remote] password_id 格式不對（%q）；到設定頁重新輸入密碼", id)
}

func (r remoteCfg) passwordHeader() string {
	return fmt.Sprintf("AGM1\x00%q\x00%q\x00%d\x00", r.Host, r.User, r.SSHPort)
}

func (t BuildTarget) PasswordRecord(password string) string {
	return t.r.passwordHeader() + password
}

func passwordIsSet(dataDir string, r remoteCfg) bool {
	p, ok, err := passwordPath(dataDir, r)
	if err != nil || !ok {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	_, set, err := readSecret(dataDir, r)
	return err == nil && set
}

func readSecret(dataDir string, r remoteCfg) (string, bool, error) {
	return readSecretWith(dataDir, r, os.ReadFile)
}

func readSecretWith(dataDir string, r remoteCfg, read func(string) ([]byte, error)) (string, bool, error) {
	p, ok, err := passwordPath(dataDir, r)
	if err != nil || !ok {
		return "", false, err
	}
	raw, err := read(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && r.PasswordID == nil {
			return "", false, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return "", false, fmt.Errorf("設定指到的密碼檔 %s 不見了；到設定頁重新輸入密碼（或清掉改用 SSH 金鑰）", p)
		}
		return "", false, err
	}
	password, bound := strings.CutPrefix(string(raw), r.passwordHeader())
	if !bound {
		return "", false, nil
	}
	s := strings.TrimRight(password, "\r\n")
	return s, s != "", nil
}

func askpassHelper(dataDir string) (string, error) {
	path := filepath.Join(dataDir, askpassFileName)
	if cur, err := os.ReadFile(path); err != nil || string(cur) != askpassScript {
		if err := os.WriteFile(path, []byte(askpassScript), 0o700); err != nil {
			return "", err
		}
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return "", err
	}
	return path, nil
}

func openSSHAtLeast84(rest string) bool {
	head := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789."))]
	parts := strings.Split(head, ".")
	major, err := parseSmallInt(parts[0])
	if err != nil {
		return false
	}
	minor := 0
	if len(parts) > 1 {
		minor, _ = parseSmallInt(parts[1])
	}
	return major > 8 || (major == 8 && minor >= 4)
}

func parseSmallInt(s string) (int, error) {
	if s == "" || !allBytes(s, isDigit) {
		return 0, errors.New("not a number")
	}
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}

func hasProgram(s starter, name string) bool {
	code, _, _, err := runOutput(s, command{Name: "sh", Args: []string{"-c", "command -v " + shQuote(name) + " >/dev/null 2>&1"}})
	return err == nil && code == 0
}

func sshSupportsAskpassRequire(s starter) bool {
	_, _, errb, err := runOutput(s, command{Name: "ssh", Args: []string{"-V"}})
	if err != nil {
		return false
	}
	_, rest, ok := strings.Cut(string(errb), "OpenSSH_")
	return ok && openSSHAtLeast84(rest)
}

func passwordModeFor(s starter, dataDir string) (passwordMode, string, error) {
	if hasProgram(s, "sshpass") {
		return passwordSshpass, "", nil
	}
	if sshSupportsAskpassRequire(s) {
		p, err := askpassHelper(dataDir)
		return passwordAskpass, p, err
	}
	return passwordNone, "", errNoPasswordMode
}

var errNoPasswordMode = errors.New("這台機器沒有 `sshpass`，ssh 也太舊（OpenSSH 8.4 以下沒有 SSH_ASKPASS_REQUIRE）。裝 sshpass、升級 ssh，或把密碼清掉改用 SSH 金鑰／agent")

func authFor(s starter, r remoteCfg, dataDir string) (sshAuth, error) {
	if r.isLocal() {
		return sshAuth{}, nil
	}
	if err := checkIdentity(r); err != nil {
		return sshAuth{}, err
	}
	pw, ok, err := readSecret(dataDir, r)
	if err != nil {
		return sshAuth{}, err
	}
	if !ok {
		return sshAuth{}, nil
	}
	mode, helper, err := passwordModeFor(s, dataDir)
	if err != nil {
		return sshAuth{}, err
	}
	return sshAuth{Mode: mode, Password: pw, AskpassHelper: helper}, nil
}

func describeAuth(r remoteCfg, dataDir string) string {
	if r.isLocal() {
		return "本機執行器（不經 ssh）"
	}
	has := passwordIsSet(dataDir, r)
	switch {
	case has && r.IdentityFile == "":
		return dataDir + " 裡的密碼檔"
	case has:
		return dataDir + " 裡的密碼檔，加上 identity_file " + r.IdentityFile
	case r.IdentityFile == "":
		return "ssh 預設的金鑰／agent（`[build.remote]` 沒設 identity_file，" + dataDir + " 也沒有密碼檔）"
	}
	return "`[build.remote] identity_file` 指的 " + r.IdentityFile
}
