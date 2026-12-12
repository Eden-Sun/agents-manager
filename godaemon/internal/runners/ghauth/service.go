package ghauth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	ghTimeout    = 40 * time.Second
	loginTimeout = 60 * time.Second
	tokenTimeout = 15 * time.Second
)

const pathFix = "export PATH=\"/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH\"\n" +
	"export NO_COLOR=1\nunset CLICOLOR_FORCE FORCE_COLOR CLICOLOR 2>/dev/null\n"

const statusScript = pathFix +
	"p=$(command -v gh 2>/dev/null)\n" +
	"printf 'AM_PATH %s\\n' \"$p\"\n" +
	"if [ -n \"$p\" ]; then\n" +
	"if out=$(gh auth status --hostname github.com --json hosts 2>/dev/null) && [ -n \"$out\" ]; then\n" +
	"printf 'AM_JSON_BEGIN\\n%s\\nAM_JSON_END\\n' \"$out\"\n" +
	"else\n" +
	"login=$(GH_HOST=github.com gh api user --jq .login 2>/dev/null) || login=\n" +
	"if [ -n \"$login\" ]; then printf 'AM_API_LOGIN %s\\n' \"$login\"; fi\n" +
	"fi\n" +
	"fi\n" +
	"exit 0\n"

const applyTokenScript = pathFix + "gh auth login --hostname github.com --git-protocol ssh --with-token --insecure-storage --skip-ssh-key"

const (
	notInstalled    = "gh 未安裝（brew install gh）"
	localNotLogged  = "本機 gh 尚未登入，無法轉發 token；改用裝置碼"
	copyUnusable    = "已把本機 token 寫入遠端，但 gh 作用中帳號仍無法使用"
	copyLocalOnly   = "copy 只適用遠端主機（本機請用裝置碼）"
	nothingToSwitch = "沒有可切換的有效 gh 帳號"
)

type Hosts interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type Deps struct {
	Hosts Hosts
	Exec  ports.HostExecPort
	HTTP  ports.APIHTTPPort
	Clock ports.Clock
	Tasks ports.BgTasks
}

type deviceSessions struct {
	mu      sync.Mutex
	byHost  map[string]*session
	epoch   map[string]uint64
	serial  map[string]uint64
	changed map[string]bool
}

type Service struct {
	d       Deps
	devices *deviceSessions
}

func New(d Deps) (Service, error) {
	if d.Hosts == nil || d.Exec == nil || d.HTTP == nil || d.Clock == nil || d.Tasks == nil {
		return Service{}, errors.New("ghauth.New：Hosts、Exec、HTTP、Clock、Tasks 必填")
	}
	return Service{d: d, devices: &deviceSessions{byHost: map[string]*session{}, epoch: map[string]uint64{}, serial: map[string]uint64{}, changed: map[string]bool{}}}, nil
}

type loginScopeKey struct{}

type loginScope struct {
	host   string
	target hosts.HostCfg
	epoch  uint64
	serial uint64
	device *session
}

func (s Service) captureLogin(host string) (*loginScope, error) {
	if host == hosts.LocalHost {
		return nil, nil
	}
	s.devices.mu.Lock()
	epoch := s.devices.epoch[host]
	s.devices.mu.Unlock()
	entry, ok := s.d.Hosts.Resolve(host)
	if !ok {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	entry.Cfg.SSHOpts = slices.Clone(entry.Cfg.SSHOpts)
	scope := &loginScope{host: host, target: entry.Cfg, epoch: epoch}
	if !s.isLoginCurrent(scope) {
		return nil, upstream("主機已更換")
	}
	return scope, nil
}

func (s Service) isLoginCurrent(scope *loginScope) bool {
	if scope == nil {
		return true
	}
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	if s.devices.epoch[scope.host] != scope.epoch {
		return false
	}
	if scope.device != nil {
		return s.devices.byHost[scope.host] == scope.device
	}
	return scope.serial == 0 || s.devices.serial[scope.host] == scope.serial
}

func sameLoginTarget(a, b hosts.HostCfg) bool {
	return a.SSH == b.SSH && a.SSHPort == b.SSHPort && slices.Equal(a.SSHOpts, b.SSHOpts)
}

func (s Service) ForgetHost(host string) {
	if s.devices == nil {
		return
	}
	s.devices.mu.Lock()
	s.devices.epoch[host]++
	s.devices.serial[host]++
	d := s.devices.byHost[host]
	if d != nil {
		s.devices.changed[host] = true
	}
	delete(s.devices.byHost, host)
	if d != nil && d.stopPoll != nil {
		d.stopPoll()
	}
	s.devices.mu.Unlock()
}

type LoginMode string

const (
	LoginAuto   LoginMode = "auto"
	LoginCopy   LoginMode = "copy"
	LoginDevice LoginMode = "device"
	LoginSwitch LoginMode = "switch"
)

func ParseLoginMode(s *string) (LoginMode, error) {
	mode := trimmed(s)
	switch LoginMode(mode) {
	case "":
		return LoginAuto, nil
	case LoginAuto, LoginCopy, LoginDevice, LoginSwitch:
		return LoginMode(mode), nil
	}
	return "", bad(fmt.Sprintf("mode must be auto, copy, device or switch (got %s)", mode))
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func (s Service) ensureHost(ctx context.Context, host string) error {
	fence, err := s.d.Hosts.CurrentFence(ctx, host)
	if err != nil {
		return up(err)
	}
	if fence == nil {
		return &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	return nil
}

func (s Service) runScript(ctx context.Context, host, script string, stdin []byte, timeout time.Duration) (string, error) {
	ctx = ports.WithExecBudget(ctx, timeout)
	if host == hosts.LocalHost {
		return s.runLocal(ctx, script, stdin)
	}
	scope, _ := ctx.Value(loginScopeKey{}).(*loginScope)
	return s.runRemote(ctx, host, script, stdin, timeout, scope)
}

func (s Service) runLocal(ctx context.Context, script string, stdin []byte) (string, error) {
	fence, err := s.d.Hosts.CurrentFence(ctx, hosts.LocalHost)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", errors.New("unknown host `local`")
	}
	res, err := s.d.Exec.Exec(ctx, *fence, script, stdin)
	if timedOut(ctx, err) {
		return "", errors.New("command timed out")
	}
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		why := strings.TrimSpace(utf8lossy.String([]byte(res.Stderr)))
		if why == "" {
			why = strings.TrimSpace(utf8lossy.String([]byte(res.Stdout)))
			if stdin != nil {
				why = "gh auth login failed"
			}
		}
		return "", errors.New(why)
	}
	return utf8lossy.String([]byte(res.Stdout)), nil
}

func (s Service) runRemote(ctx context.Context, host, script string, stdin []byte, timeout time.Duration, scope *loginScope) (string, error) {
	var entry hostexec.HostEntry
	var res ports.ExecResult
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var ok bool
		entry, ok = s.d.Hosts.Resolve(host)
		if !ok {
			if scope != nil {
				return "", errors.New("主機已更換")
			}
			return "", fmt.Errorf("unknown host `%s`", host)
		}
		if scope != nil && (!s.isLoginCurrent(scope) || scope.host != host || !sameLoginTarget(scope.target, entry.Cfg)) {
			return "", errors.New("主機已更換")
		}
		fence := ports.HostFence{HostID: host, Generation: entry.Generation}
		res, err = s.d.Exec.Exec(ctx, fence, hosts.RemotePathPrefix(entry.Cfg.RemotePath)+script, stdin)
		var pe *ports.PortError
		if scope != nil && attempt == 0 && ctx.Err() == nil && errors.As(err, &pe) && pe.Kind == ports.PortConflict && strings.HasPrefix(pe.Message, "stale host fence for ") {
			continue
		}
		break
	}

	target := entry.Cfg.SSH
	if timedOut(ctx, err) {
		if stdin != nil {
			return "", fmt.Errorf("ssh to %s timed out", target)
		}
		return "", fmt.Errorf("ssh to %s timed out after %ds", target, int(timeout.Seconds()))
	}
	if res.ExitCode != 0 {
		why := strings.TrimSpace(utf8lossy.String([]byte(res.Stderr)))
		if why == "" {
			why = "no stderr"
		}
		return "", fmt.Errorf("ssh %s failed (exit status: %d): %s", target, res.ExitCode, why)
	}
	if err != nil {
		return "", err
	}
	return utf8lossy.String([]byte(res.Stdout)), nil
}

func timedOut(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
}

func (s Service) readStatus(ctx context.Context, host string) (Status, error) {
	out, err := s.runScript(ctx, host, statusScript, nil, ghTimeout)
	if err != nil {
		return Status{}, up(err)
	}
	return ParseProbe(out), nil
}

func (s Service) switchUser(ctx context.Context, host, user string) error {
	script := pathFix + "gh auth switch --hostname github.com --user " + hosts.SHQuote(user)
	if _, err := s.runScript(ctx, host, script, nil, ghTimeout); err != nil {
		return up(err)
	}
	return nil
}

func (s Service) logoutUser(ctx context.Context, host, user string) error {
	script := pathFix + "gh auth logout --hostname github.com --user " + hosts.SHQuote(user)
	if _, err := s.runScript(ctx, host, script, nil, ghTimeout); err != nil {
		return up(err)
	}
	return nil
}

func (s Service) dropInvalidActive(ctx context.Context, host string, st Status) (bool, error) {
	var invalid, valid *Account
	for i := range st.Accounts {
		a := &st.Accounts[i]
		if invalid == nil && a.Active && !a.OK {
			invalid = a
		}
		if valid == nil && a.OK {
			valid = a
		}
	}
	if invalid == nil || valid == nil {
		return false, nil
	}
	if err := s.logoutUser(ctx, host, invalid.Login); err != nil {
		return false, err
	}
	_ = s.switchUser(ctx, host, valid.Login)
	return true, nil
}

func (s Service) applyToken(ctx context.Context, host string, token secret) error {
	value := strings.TrimSpace(token.value)
	if value == "" {
		return bad("empty github token")
	}
	if _, err := s.runScript(ctx, host, applyTokenScript, []byte(value+"\n"), loginTimeout); err != nil {
		return up(errors.New(strings.ReplaceAll(err.Error(), value, "<redacted>")))
	}
	return nil
}

func localNotLoggedIn() *ports.LcError {
	return ports.NewLcConflict("local_gh_not_logged_in", map[string]any{"message": localNotLogged})
}

func (s Service) localToken(ctx context.Context) (secret, error) {
	out, err := s.runScript(ctx, hosts.LocalHost, pathFix+"gh auth token --hostname github.com", nil, tokenTimeout)
	if err != nil {
		return secret{}, localNotLoggedIn()
	}
	token := strings.TrimSpace(out)
	if token == "" || strings.ContainsAny(token, " \n") {
		return secret{}, localNotLoggedIn()
	}
	return secret{value: token}, nil
}

func (s Service) Status(ctx context.Context, host string) (map[string]any, error) {
	if err := s.ensureHost(ctx, host); err != nil {
		return nil, err
	}
	st, err := s.readStatus(ctx, host)
	if err != nil {
		return nil, err
	}
	if st.LoggedIn() {
		s.abortDevice(host)
	}
	return s.overlayJSON(host, st), nil
}

func (s Service) Cancel(ctx context.Context, host string) (map[string]any, error) {
	if err := s.ensureHost(ctx, host); err != nil {
		return nil, err
	}
	s.devices.mu.Lock()
	s.devices.serial[host]++
	if d := s.devices.byHost[host]; d != nil {
		delete(s.devices.byHost, host)
		if d.stopPoll != nil {
			d.stopPoll()
		}
	}
	delete(s.devices.changed, host)
	s.devices.mu.Unlock()
	st, err := s.readStatus(ctx, host)
	if err != nil {
		return nil, err
	}
	return st.toJSON(host, "cancel", nil, nil), nil
}

func (s Service) Login(ctx context.Context, host string, mode, user *string) (map[string]any, error) {
	s.devices.mu.Lock()
	s.devices.serial[host]++
	serial := s.devices.serial[host]
	s.devices.mu.Unlock()
	if host == hosts.LocalHost {
		if err := s.ensureHost(ctx, host); err != nil {
			return nil, err
		}
	}
	scope, err := s.captureLogin(host)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		scope = &loginScope{host: host}
	}
	scope.serial = serial
	ctx = context.WithValue(ctx, loginScopeKey{}, scope)
	m, err := ParseLoginMode(mode)
	if err != nil {
		return nil, err
	}
	s.devices.mu.Lock()
	if s.devices.serial[host] != serial || (host != hosts.LocalHost && s.devices.epoch[host] != scope.epoch) {
		s.devices.mu.Unlock()
		return nil, upstream("主機已更換")
	}
	delete(s.devices.changed, host)
	s.devices.mu.Unlock()
	switch m {
	case LoginAuto:
		return s.loginAuto(ctx, host)
	case LoginCopy:
		return s.loginCopy(ctx, host)
	case LoginDevice:
		return s.loginDevice(ctx, host)
	case LoginSwitch:
		return s.loginSwitch(ctx, host, trimmed(user))
	}
	return nil, bad("mode must be auto, copy, device or switch (got " + string(m) + ")")
}

func (s Service) loginAuto(ctx context.Context, host string) (map[string]any, error) {
	st, err := s.readStatus(ctx, host)
	if err != nil {
		return nil, err
	}
	if !st.Installed {
		return nil, upstream(notInstalled)
	}
	if !st.StatusKnown() {
		return s.loginDevice(ctx, host)
	}
	if st.LoggedIn() {
		s.abortLoginDevice(ctx, host)
		return st.toJSON(host, "auto", nil, nil), nil
	}
	if user, ok := st.Switchable(); ok && s.switchUser(ctx, host, user) == nil {
		now, err := s.readStatus(ctx, host)
		if err != nil {
			return nil, err
		}
		if now.LoggedIn() {
			s.abortLoginDevice(ctx, host)
			return now.toJSON(host, "switch", nil, nil), nil
		}
	}
	dropped, err := s.dropInvalidActive(ctx, host, st)
	if err != nil {
		return nil, err
	}
	if dropped {
		now, err := s.readStatus(ctx, host)
		if err != nil {
			return nil, err
		}
		if now.LoggedIn() {
			s.abortLoginDevice(ctx, host)
			return now.toJSON(host, "switch", nil, nil), nil
		}
	}
	if host != hosts.LocalHost {
		if local, err := s.readStatus(ctx, hosts.LocalHost); err == nil && shouldAutoCopy(host, st.StatusKnown(), local.LoggedIn()) {
			return s.loginCopy(ctx, host)
		}
	}
	return s.loginDevice(ctx, host)
}

func shouldAutoCopy(host string, remoteStatusKnown, localLoggedIn bool) bool {
	return host != hosts.LocalHost && remoteStatusKnown && localLoggedIn
}

func (s Service) loginSwitch(ctx context.Context, host, user string) (map[string]any, error) {
	st, err := s.readStatus(ctx, host)
	if err != nil {
		return nil, err
	}
	if user == "" {
		var ok bool
		if user, ok = st.Switchable(); !ok {
			return nil, bad(nothingToSwitch)
		}
	}
	if err := s.switchUser(ctx, host, user); err != nil {
		return nil, err
	}
	if st, err = s.readStatus(ctx, host); err != nil {
		return nil, err
	}
	if st.LoggedIn() {
		s.abortLoginDevice(ctx, host)
	}
	return st.toJSON(host, "switch", nil, nil), nil
}

func (s Service) loginCopy(ctx context.Context, host string) (map[string]any, error) {
	if host == hosts.LocalHost {
		return nil, bad(copyLocalOnly)
	}
	local, err := s.readStatus(ctx, hosts.LocalHost)
	if err != nil {
		return nil, err
	}
	if !local.LoggedIn() {
		return nil, localNotLoggedIn()
	}
	token, err := s.localToken(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.applyToken(ctx, host, token); err != nil {
		return nil, err
	}
	if account, ok := local.Account(); ok {
		_ = s.switchUser(ctx, host, account)
	}
	st, err := s.readStatus(ctx, host)
	if err != nil {
		return nil, err
	}
	if !st.LoggedIn() {
		_, _ = s.dropInvalidActive(ctx, host, st)
		if st, err = s.readStatus(ctx, host); err != nil {
			return nil, err
		}
	}
	if !st.LoggedIn() {
		return nil, upstream(copyUnusable)
	}
	s.abortLoginDevice(ctx, host)
	return st.toJSON(host, "copy", nil, nil), nil
}
