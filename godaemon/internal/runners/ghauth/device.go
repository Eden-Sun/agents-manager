package ghauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	deviceTransientMaxBackoff = 30 * time.Second
	httpConnectTimeout        = 10 * time.Second
	httpTimeout               = 20 * time.Second
	httpMaxBody               = 1 << 20
	maxDeviceSeconds          = 1 << 32
)

const (
	oauthClientID     = "178c6fc778ccc68e1d6a"
	oauthClientSecret = "34ddeff2b558a23d38fba8a6de74f086ede1cc0b"
	oauthScopes       = "repo read:org gist"
)

const (
	deviceCodeURL  = "https://github.com/login/device/code"
	accessTokenURL = "https://github.com/login/oauth/access_token"
	verifyURL      = "https://github.com/login/device"
)

const (
	deviceExpired = "裝置碼已過期，請再點一次登入"
	deviceDenied  = "GitHub 拒絕授權"
)

type session struct {
	userCode                string
	verificationURI         string
	verificationURIComplete *string
	expiresAt               ports.MonoTime
	errorText               *string
	deviceCode              secret
	stopPoll                context.CancelFunc
}

func (s Service) pendingJSON(d *session) map[string]any {
	return map[string]any{
		"user_code":                 d.userCode,
		"verification_uri":          d.verificationURI,
		"verification_uri_complete": d.verificationURIComplete,
		"expires_in":                int64(s.remaining(d.expiresAt) / time.Second),
	}
}

func (s Service) remaining(expiresAt ports.MonoTime) time.Duration {
	return max(time.Duration(expiresAt-s.d.Clock.MonoNow()), 0)
}

func (s Service) overlayJSON(host string, st Status) map[string]any {
	var pending, errorText any
	s.devices.mu.Lock()
	if s.devices.changed[host] {
		errorText = "主機已更換"
	}
	if d := s.devices.byHost[host]; d != nil {
		switch {
		case d.errorText != nil:
			errorText = *d.errorText
		case s.remaining(d.expiresAt) > 0 && !st.LoggedIn():
			pending = s.pendingJSON(d)
		}
	}
	s.devices.mu.Unlock()
	return st.toJSON(host, nil, pending, errorText)
}

func (s Service) abortDevice(host string) {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	d := s.devices.byHost[host]
	if d == nil {
		return
	}
	delete(s.devices.byHost, host)
	if d.stopPoll != nil {
		d.stopPoll()
	}
}

func (s Service) abortLoginDevice(ctx context.Context, host string) {
	scope, _ := ctx.Value(loginScopeKey{}).(*loginScope)
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	if scope == nil || s.devices.serial[host] != scope.serial || s.devices.epoch[host] != scope.epoch {
		return
	}
	if old := s.devices.byHost[host]; old != nil {
		delete(s.devices.byHost, host)
		if old.stopPoll != nil {
			old.stopPoll()
		}
	}
}

func (s Service) loginDevice(ctx context.Context, host string) (map[string]any, error) {
	st, err := s.readStatus(ctx, host)
	if err != nil {
		return nil, err
	}
	if !st.Installed {
		return nil, upstream(notInstalled)
	}
	scope, _ := ctx.Value(loginScopeKey{}).(*loginScope)
	if scope == nil || !s.isLoginCurrent(scope) {
		return nil, upstream("主機已更換")
	}
	started, err := s.startDevice(ctx)
	if err != nil {
		return nil, up(err)
	}
	expiresAt := s.d.Clock.MonoNow() + ports.MonoTime(seconds(max(started.expiresIn, 30)))
	pollCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	d := &session{
		userCode:                started.userCode,
		verificationURI:         started.verificationURI,
		verificationURIComplete: started.verificationURIComplete,
		expiresAt:               expiresAt,
		deviceCode:              started.deviceCode,
		stopPoll:                stop,
	}
	pending := s.pendingJSON(d)
	s.devices.mu.Lock()
	if s.devices.epoch[host] != scope.epoch || s.devices.serial[host] != scope.serial {
		s.devices.mu.Unlock()
		stop()
		return nil, upstream("主機已更換")
	}
	if old := s.devices.byHost[host]; old != nil && old.stopPoll != nil {
		old.stopPoll()
	}
	s.devices.byHost[host] = d
	s.devices.mu.Unlock()
	interval := seconds(max(started.interval, 5))
	pollScope := *scope
	pollScope.device = d
	s.d.Tasks.Go(pollCtx, "gh-device-poll", func(task context.Context) {
		defer stop()
		task = context.WithValue(task, loginScopeKey{}, &pollScope)
		s.pollDevice(task, host, started.deviceCode, expiresAt, interval)
	})
	return st.toJSON(host, "device", pending, nil), nil
}

func seconds(n uint64) time.Duration {
	return time.Duration(min(n, maxDeviceSeconds)) * time.Second
}

type deviceStart struct {
	deviceCode              secret
	userCode                string
	verificationURI         string
	verificationURIComplete *string
	expiresIn               uint64
	interval                uint64
}

type deviceCodeResponse struct {
	DeviceCode              *string `json:"device_code"`
	UserCode                *string `json:"user_code"`
	VerificationURI         *string `json:"verification_uri"`
	VerificationURIComplete *string `json:"verification_uri_complete"`
	ExpiresIn               *uint64 `json:"expires_in"`
	Interval                *uint64 `json:"interval"`
	Error                   *string `json:"error"`
	ErrorDescription        *string `json:"error_description"`
}

type httpReply struct {
	status  int
	body    string
	readErr error
}

func (s Service) postForm(ctx context.Context, url, form string) (httpReply, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	connect := time.AfterFunc(httpConnectTimeout, cancel)
	defer connect.Stop()
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connect.Stop() }})
	sendErr := fmt.Errorf("error sending request for url (%s)", url)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(form))
	if err != nil {
		return httpReply{}, sendErr
	}
	req.Header.Set("User-Agent", "agents-manager")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := http.Client{Transport: s.d.HTTP, Timeout: httpTimeout}
	res, err := client.Do(req)
	if err != nil {
		return httpReply{}, sendErr
	}
	defer res.Body.Close()
	raw, err := httpx.ReadCapped(res.Body, httpMaxBody)
	if err != nil {
		return httpReply{status: res.StatusCode, readErr: errors.New("error decoding response body")}, nil
	}
	return httpReply{status: res.StatusCode, body: utf8lossy.String(raw)}, nil
}

func (s Service) startDevice(ctx context.Context) (deviceStart, error) {
	form := "client_id=" + oauthClientID + "&scope=" + strings.ReplaceAll(oauthScopes, " ", "%20")
	reply, err := s.postForm(ctx, deviceCodeURL, form)
	if err != nil {
		return deviceStart{}, fmt.Errorf("github device code: %w", err)
	}
	var parsed deviceCodeResponse
	if serdejson.UnmarshalString(reply.body, &parsed) != nil {
		parsed = deviceCodeResponse{}
	}
	if parsed.Error != nil {
		if parsed.ErrorDescription != nil {
			return deviceStart{}, errors.New(*parsed.ErrorDescription)
		}
		return deviceStart{}, errors.New(*parsed.Error)
	}
	if parsed.DeviceCode == nil || *parsed.DeviceCode == "" {
		return deviceStart{}, fmt.Errorf("github device code http %d: missing device_code", reply.status)
	}
	if parsed.UserCode == nil || *parsed.UserCode == "" {
		return deviceStart{}, errors.New("github device code: missing user_code")
	}
	out := deviceStart{
		deviceCode:      secret{value: *parsed.DeviceCode},
		userCode:        *parsed.UserCode,
		verificationURI: verifyURL,
		expiresIn:       900,
		interval:        5,
	}
	if parsed.VerificationURI != nil && *parsed.VerificationURI != "" {
		out.verificationURI = *parsed.VerificationURI
	}
	if parsed.VerificationURIComplete != nil && *parsed.VerificationURIComplete != "" {
		out.verificationURIComplete = parsed.VerificationURIComplete
	}
	if parsed.ExpiresIn != nil {
		out.expiresIn = *parsed.ExpiresIn
	}
	if parsed.Interval != nil {
		out.interval = *parsed.Interval
	}
	return out, nil
}

type pollKind int

const (
	pollPending pollKind = iota + 1
	pollSlowDown
	pollDenied
	pollExpired
	pollOAuthError
	pollToken
)

type tokenPoll struct {
	kind    pollKind
	message string
	token   secret
}

type tokenResponse struct {
	AccessToken      *string `json:"access_token"`
	Error            *string `json:"error"`
	ErrorDescription *string `json:"error_description"`
}

func (s Service) exchangeToken(ctx context.Context, deviceCode secret) (tokenPoll, error) {
	form := "client_id=" + oauthClientID + "&client_secret=" + oauthClientSecret + "&device_code=" + urlEncode(deviceCode.value) +
		"&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code"
	reply, err := s.postForm(ctx, accessTokenURL, form)
	if err != nil {
		return tokenPoll{}, fmt.Errorf("github access_token: %w", err)
	}
	if reply.readErr != nil {
		return tokenPoll{}, fmt.Errorf("github access_token response: %w", reply.readErr)
	}
	return parseTokenResponse(reply.status, reply.body)
}

func parseTokenResponse(status int, text string) (tokenPoll, error) {
	var parsed tokenResponse
	if serdejson.UnmarshalString(text, &parsed) != nil {
		return tokenPoll{}, fmt.Errorf("github access_token: invalid response (HTTP %d)", status)
	}
	if parsed.Error != nil {
		switch *parsed.Error {
		case "authorization_pending":
			return tokenPoll{kind: pollPending}, nil
		case "slow_down":
			return tokenPoll{kind: pollSlowDown}, nil
		case "access_denied":
			return tokenPoll{kind: pollDenied}, nil
		case "expired_token":
			return tokenPoll{kind: pollExpired}, nil
		}
		message := *parsed.Error
		if parsed.ErrorDescription != nil {
			message = *parsed.ErrorDescription
		}
		return tokenPoll{kind: pollOAuthError, message: message}, nil
	}
	if status >= 500 && status <= 599 {
		return tokenPoll{}, fmt.Errorf("github access_token: temporary HTTP %d", status)
	}
	if status >= 200 && status <= 299 && parsed.AccessToken != nil && *parsed.AccessToken != "" {
		return tokenPoll{kind: pollToken, token: secret{value: *parsed.AccessToken}}, nil
	}
	return tokenPoll{}, fmt.Errorf("github access_token: empty response (HTTP %d)", status)
}

func urlEncode(s string) string {
	var out strings.Builder
	for _, b := range []byte(s) {
		switch {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '-', b == '_', b == '.', b == '~':
			out.WriteByte(b)
		default:
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

func (s Service) setDeviceError(ctx context.Context, host string, deviceCode secret, message string) {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if d := s.devices.byHost[host]; d != nil && d.deviceCode == deviceCode {
		redacted := RedactSecrets(message)
		d.errorText = &redacted
		d.stopPoll = nil
	}
}

func (s Service) stillPolling(host string, deviceCode secret) bool {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	d := s.devices.byHost[host]
	return d != nil && d.deviceCode == deviceCode && d.errorText == nil
}

func (s Service) pollDevice(ctx context.Context, host string, deviceCode secret, expiresAt ports.MonoTime, interval time.Duration) {
	interval = max(interval, time.Second)
	retry := interval
	for {
		left := s.remaining(expiresAt)
		if left == 0 {
			s.setDeviceError(ctx, host, deviceCode, deviceExpired)
			return
		}
		if s.d.Clock.Sleep(ctx, min(retry, left)) != nil {
			return
		}
		if s.remaining(expiresAt) == 0 {
			s.setDeviceError(ctx, host, deviceCode, deviceExpired)
			return
		}
		if !s.stillPolling(host, deviceCode) {
			return
		}
		poll, err := s.exchangeToken(ctx, deviceCode)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			retry = max(min(retry*2, deviceTransientMaxBackoff), interval)
			continue
		}
		switch poll.kind {
		case pollPending:
			retry = interval
		case pollSlowDown:
			interval += 5 * time.Second
			retry = interval
		case pollDenied:
			s.setDeviceError(ctx, host, deviceCode, deviceDenied)
			return
		case pollExpired:
			s.setDeviceError(ctx, host, deviceCode, deviceExpired)
			return
		case pollOAuthError:
			s.setDeviceError(ctx, host, deviceCode, poll.message)
			return
		case pollToken:
			s.finishDevice(ctx, host, deviceCode, poll.token)
			return
		}
	}
}

func (s Service) finishDevice(ctx context.Context, host string, deviceCode, token secret) {
	if err := s.applyToken(ctx, host, token); err != nil {
		message := RedactSecrets(err.Error())
		var lc *ports.LcError
		if errors.As(err, &lc) {
			message = lcMessage(lc)
		}
		s.setDeviceError(ctx, host, deviceCode, message)
		return
	}
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	if d := s.devices.byHost[host]; d != nil && d.deviceCode == deviceCode {
		delete(s.devices.byHost, host)
	}
}
