package consolebalance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	loginURL         = "https://api.openai.com/dashboard/onboarding/login"
	creditGrantsURL  = "https://api.openai.com/v1/dashboard/billing/credit_grants"
	tokenURL         = "https://auth.openai.com/oauth/token"
	openAIBudget     = 30 * time.Second
	refreshWhenLeft  = 24 * 3600
	maxResponseBytes = 32 << 20
	openAIUserAgent  = "agents-manager/0.3.3"
)

func dig(v any, path ...string) any {
	for _, key := range path {
		m, _ := v.(map[string]any)
		v = m[key]
	}
	return v
}

func textAt(v any, path ...string) string {
	s, _ := dig(v, path...).(string)
	return s
}

func numberAt(v any, key string) (float64, bool) {
	n, ok := dig(v, key).(json.Number)
	if !ok {
		return 0, false
	}
	f, err := serdejson.ParseFloat(n.String())
	return f, err == nil
}

func tokenClaims(token string) (exp *int64, clientID string) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 || strings.ContainsAny(parts[1], "\r\n") {
		return nil, ""
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, ""
	}
	var payload any
	if serdejson.Unmarshal(raw, &payload) != nil {
		return nil, ""
	}
	if n, ok := dig(payload, "exp").(json.Number); ok {
		if v, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
			exp = &v
		}
	}
	return exp, textAt(payload, "client_id")
}

type organization struct {
	id       string
	title    *string
	personal bool
}

func organizationsOf(login any) []organization {
	list, _ := dig(login, "user", "orgs", "data").([]any)
	var out []organization
	for _, entry := range list {
		id, ok := dig(entry, "id").(string)
		if !ok {
			continue
		}
		org := organization{id: id}
		if title, ok := dig(entry, "title").(string); ok {
			org.title = &title
		}
		org.personal, _ = dig(entry, "personal").(bool)
		out = append(out, org)
	}
	return out
}

func pickOrganization(orgs []organization, configured string) *organization {
	if id := strings.TrimSpace(configured); id != "" {
		for i := range orgs {
			if orgs[i].id == id {
				return &orgs[i]
			}
		}
		return nil
	}
	var business []*organization
	for i := range orgs {
		if !orgs[i].personal {
			business = append(business, &orgs[i])
		}
	}
	switch {
	case len(business) == 1:
		return business[0]
	case len(orgs) > 0:
		return &orgs[0]
	}
	return nil
}

func expiryDay(seconds float64, zone *time.Location) *string {
	const earliest, latest = -8334601228800, 8210266876799
	if seconds < earliest || seconds > latest {
		return nil
	}
	day := dayText(time.Unix(int64(seconds), 0).In(zone))
	return &day
}

func creditGrants(doc any, zone *time.Location) (map[string]any, bool) {
	available, ok := numberAt(doc, "total_available")
	if !ok {
		return nil, false
	}
	granted, _ := numberAt(doc, "total_granted")
	used, _ := numberAt(doc, "total_used")
	grants := []grant{}
	list, _ := dig(doc, "grants", "data").([]any)
	for _, entry := range list {
		total, ok := numberAt(entry, "grant_amount")
		if !ok {
			continue
		}
		spent, _ := numberAt(entry, "used_amount")
		g := grant{Remaining: max(total-spent, 0), Total: total}
		if at, ok := numberAt(entry, "expires_at"); ok {
			g.ExpiresOn = expiryDay(at, zone)
		}
		grants = append(grants, g)
	}
	return map[string]any{"total_available_usd": available, "total_granted_usd": granted, "total_used_usd": used, "grants": grants}, true
}

type openAICall struct {
	s         *Service
	statePath string
}

var errRequestTimeout = errors.New("timeout")

func (c openAICall) send(ctx context.Context, method, url, bearer, org string, body any) (int, []byte, error) {
	var payload io.Reader
	if body != nil {
		raw, err := serdejson.MarshalSorted(body)
		if err != nil {
			return 0, nil, errors.New("network")
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return 0, nil, errors.New("network")
	}
	req.Header.Set("User-Agent", openAIUserAgent)
	req.Header.Set("Accept", "*/*")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if org != "" {
		req.Header.Set("OpenAI-Organization", org)
	}
	resp, err := c.s.HTTP.RoundTrip(req)
	if err != nil {
		var timeout interface{ Timeout() bool }
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
			return 0, nil, errRequestTimeout
		}
		return 0, nil, errors.New("network")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes {
		raw = nil
	}
	return resp.StatusCode, raw, nil
}

func success(code int) bool { return code >= 200 && code < 300 }

func detachedBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	out := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(out, deadline)
	}
	return out, func() {}
}

func (c openAICall) refresh(ctx context.Context, state map[string]any, clientID, refreshToken string) (string, error) {
	ctx, cancel := detachedBudget(ctx)
	defer cancel()
	code, raw, err := c.send(ctx, http.MethodPost, tokenURL, "", "", map[string]any{
		"grant_type": "refresh_token", "client_id": clientID, "refresh_token": refreshToken,
	})
	if err != nil {
		return "", err
	}
	if !success(code) {
		return "", fmt.Errorf("refresh_http_%d", code)
	}
	var body any
	if serdejson.Unmarshal(raw, &body) != nil {
		return "", errors.New("refresh_parse")
	}
	access := textAt(body, "access_token")
	if access == "" {
		return "", errors.New("refresh_parse")
	}
	next := maps.Clone(state)
	next["access_token"] = access
	for _, key := range []string{"refresh_token", "id_token"} {
		if token := textAt(body, key); token != "" {
			next[key] = token
		}
	}
	out, err := serdejson.MarshalSorted(next)
	if err != nil || c.s.writeOpenAIState(ctx, c.statePath, out) != nil {
		return "", errors.New("state_write")
	}
	return access, nil
}

func (s *Service) writeOpenAIState(ctx context.Context, path string, data []byte) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
	defer cancel()
	dir, err := s.newStateDir(ctx, path)
	if err != nil {
		return err
	}
	defer removeStateDirBounded(ctx, dir)
	tmp := filepath.Join(dir, "state.json")
	if err := s.Files.WriteFileAtomic(ctx, tmp, data, 0o600); err != nil {
		return errors.New("state_temp_write")
	}
	return s.replaceStateFile(ctx, tmp, path)
}

func failure(reason string) snapshot { return snapshot{status: statusError, reason: reason} }

func loggedOut(reason string) snapshot { return snapshot{status: statusLoggedOut, reason: reason} }

func (s *Service) fetchOpenAI(ctx context.Context, t target) snapshot {
	limited, cancel := context.WithTimeout(ctx, openAIBudget)
	defer cancel()
	out := s.readCredits(limited, t)
	if out.status != statusOK && errors.Is(limited.Err(), context.DeadlineExceeded) {
		return failure("timeout")
	}
	return out
}

func (s *Service) refreshFailedFor(fingerprint string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fingerprint != "" && s.refreshFailed == fingerprint
}

func (s *Service) markRefreshFailed(fingerprint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshFailed = fingerprint
}

func (s *Service) readCredits(ctx context.Context, t target) snapshot {
	raw, err := s.Files.ReadFile(ctx, t.statePath, 0)
	if err != nil || !utf8.Valid(raw) {
		return failure("state_read")
	}
	var doc any
	if serdejson.Unmarshal(raw, &doc) != nil {
		return failure("state_parse")
	}
	state, _ := doc.(map[string]any)
	access := textAt(doc, "access_token")
	if access == "" {
		return failure("state_parse")
	}
	call := openAICall{s: s, statePath: t.statePath}
	exp, clientID := tokenClaims(access)
	now := s.Clock.Now().Unix()
	if exp != nil && *exp < now+refreshWhenLeft {
		refreshToken, fingerprint := textAt(doc, "refresh_token"), ""
		if refreshToken != "" {
			sum := sha256.Sum256([]byte(refreshToken))
			fingerprint = hex.EncodeToString(sum[:])
		}
		switch {
		case s.refreshFailedFor(fingerprint):
			if *exp <= now {
				return loggedOut("refresh_failed")
			}
		case clientID == "" || refreshToken == "":
			return loggedOut("refresh_unavailable")
		default:
			fresh, err := call.refresh(ctx, state, clientID, refreshToken)
			if err != nil {
				if errors.Is(err, errRequestTimeout) {
					return failure("timeout")
				}
				if ctx.Err() == nil {
					s.markRefreshFailed(fingerprint)
					slog.Warn("openai console balance: token refresh failed", "error", err)
				}
				return loggedOut("refresh_failed")
			}
			access = fresh
		}
	}

	code, raw, err := call.send(ctx, http.MethodPost, loginURL, access, "", map[string]any{})
	switch {
	case err != nil:
		return failure(err.Error())
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return loggedOut("login_rejected")
	case !success(code):
		return failure(fmt.Sprintf("login_http_%d", code))
	}
	var login any
	if serdejson.Unmarshal(raw, &login) != nil {
		return failure("login_parse")
	}
	session := textAt(login, "user", "session", "sensitive_id")
	if session == "" {
		return failure("login_parse")
	}
	org := pickOrganization(organizationsOf(login), t.orgID)
	if org == nil {
		return failure("no_org")
	}

	code, raw, err = call.send(ctx, http.MethodGet, creditGrantsURL, session, org.id, nil)
	switch {
	case err != nil:
		return failure(err.Error())
	case !success(code):
		return failure(fmt.Sprintf("credit_grants_http_%d", code))
	}
	var credits any
	if serdejson.Unmarshal(raw, &credits) != nil {
		return failure("credit_grants_parse")
	}
	data, ok := creditGrants(credits, t.zone)
	if !ok {
		return failure("credit_grants_parse")
	}
	if org.title != nil {
		data["org_title"] = *org.title
	}
	return snapshot{status: statusOK, data: data}
}
