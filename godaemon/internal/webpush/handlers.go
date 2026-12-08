package webpush

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type PrincipalKind int

const (
	PrincipalUser PrincipalKind = iota
	PrincipalBot
	PrincipalOther
)

type Principal struct {
	Kind  PrincipalKind
	BotID string
}

func userOnly(p Principal) error {
	if p.Kind != PrincipalUser {
		return &ports.LcError{
			Kind: ports.LcForbidden,
			Body: map[string]any{"error": "forbidden", "reason": "user_only"},
		}
	}
	return nil
}

func badRequest(reason string) error {
	return &ports.LcError{
		Kind: ports.LcBadValue,
		Body: map[string]any{"error": "bad_request", "reason": reason},
	}
}

func upstreamErr(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func (s *Service) GetVAPIDKey(ctx context.Context, p Principal) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	s.fileMu.Lock()
	sk, err := loadOrCreateKey(ctx, s.d.FS, s.d.DataDir)
	s.fileMu.Unlock()
	if err != nil {
		return nil, upstreamErr(err)
	}
	pub, err := PublicKeyB64(sk)
	if err != nil {
		return nil, upstreamErr(err)
	}
	return map[string]any{"public_key": pub}, nil
}

func (s *Service) ListSubscriptions(ctx context.Context, p Principal) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	s.fileMu.Lock()
	subs := loadSubs(ctx, s.d.FS, s.d.DataDir)
	s.fileMu.Unlock()
	out := make([]map[string]any, 0, len(subs))
	for _, sub := range subs {
		out = append(out, map[string]any{
			"endpoint":   sub.Endpoint,
			"created_at": sub.CreatedAt,
		})
	}
	return map[string]any{"subscriptions": out}, nil
}

type SubKeys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

type SubInput struct {
	Endpoint string  `json:"endpoint"`
	Keys     SubKeys `json:"keys"`
	Origin   *string `json:"origin,omitempty" serde:"default"`
}

func normalizeHTTPSOrigin(raw *string) *string {
	if raw == nil {
		return nil
	}
	u, err := url.Parse(*raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	norm := "https://" + host
	if port := u.Port(); port != "" && port != "443" {
		norm += ":" + port
	}
	return &norm
}

func (s *Service) Subscribe(ctx context.Context, p Principal, input SubInput) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	u, err := url.Parse(input.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || len(input.Endpoint) > 2048 {
		return nil, badRequest("invalid_endpoint")
	}
	p256dhTrim := strings.TrimRight(input.Keys.P256dh, "=")
	uaBytes, err := b64URL.DecodeString(p256dhTrim)
	if err != nil {
		return nil, badRequest("invalid_p256dh")
	}
	if _, err := ParsePublicKeySEC1(uaBytes); err != nil {
		return nil, badRequest("invalid_p256dh")
	}
	authTrim := strings.TrimRight(input.Keys.Auth, "=")
	authBytes, err := b64URL.DecodeString(authTrim)
	if err != nil || len(authBytes) != 16 {
		return nil, badRequest("invalid_auth")
	}
	origin := normalizeHTTPSOrigin(input.Origin)

	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	subs := loadSubs(ctx, s.d.FS, s.d.DataDir)
	sub := Subscription{
		Endpoint:  input.Endpoint,
		P256dh:    p256dhTrim,
		Auth:      authTrim,
		CreatedAt: db.Now(),
		Origin:    origin,
	}
	existed := false
	for i := range subs {
		if subs[i].Endpoint == sub.Endpoint {
			subs[i] = sub
			existed = true
			break
		}
	}
	if !existed {
		if len(subs) >= MaxSubscriptions {
			return nil, badRequest("too_many_subscriptions")
		}
		subs = append(subs, sub)
	}
	if err := saveSubs(ctx, s.d.FS, s.d.DataDir, subs); err != nil {
		return nil, upstreamErr(err)
	}
	return map[string]any{
		"ok":      true,
		"created": !existed,
		"count":   len(subs),
	}, nil
}

func (s *Service) Unsubscribe(ctx context.Context, p Principal, endpoint string) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	subs := loadSubs(ctx, s.d.FS, s.d.DataDir)
	before := len(subs)
	subs = slices.DeleteFunc(subs, func(sub Subscription) bool {
		return sub.Endpoint == endpoint
	})
	if len(subs) != before {
		if err := saveSubs(ctx, s.d.FS, s.d.DataDir, subs); err != nil {
			return nil, upstreamErr(err)
		}
	}
	return map[string]any{
		"ok":      true,
		"removed": before - len(subs),
	}, nil
}

func (s *Service) TestPush(ctx context.Context, p Principal) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	payload := map[string]any{
		"title": "AG Man",
		"body":  "測試通知：推播正常 ✅",
		"tag":   "test",
		"url":   "/",
	}
	subject := s.configuredSubject(ctx)
	res := s.BroadcastDetail(ctx, subject, payload)
	return map[string]any{
		"sent":    res.Sent,
		"removed": res.Removed,
		"failed":  res.Failed,
		"reasons": res.Reasons,
	}, nil
}

func (s *Service) GetSettings(ctx context.Context, p Principal) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	return settingsMap(ctx, s.d.FS, s.d.DataDir), nil
}

type SettingsInput struct {
	MainBots                  *bool `json:"main_bots,omitempty" serde:"default"`
	JevFilter                 *bool `json:"jev_filter,omitempty" serde:"default"`
	Hosts                     *bool `json:"hosts,omitempty" serde:"default"`
	OtherBots                 *bool `json:"other_bots,omitempty" serde:"default"`
	Updates                   *bool `json:"updates,omitempty" serde:"default"`
	ResetCredits              *bool `json:"reset_credits,omitempty" serde:"default"`
	Auth                      *bool `json:"auth,omitempty" serde:"default"`
	Quota                     *bool `json:"quota,omitempty" serde:"default"`
	Schedules                 *bool `json:"schedules,omitempty" serde:"default"`
	Ops                       *bool `json:"ops,omitempty" serde:"default"`
	NewModels                 *bool `json:"new_models,omitempty" serde:"default"`
	SuppressWhenDesktopActive *bool `json:"suppress_when_desktop_active,omitempty" serde:"default"`
}

func (s *Service) PutSettings(ctx context.Context, p Principal, input SettingsInput) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	cur := settingsMap(ctx, s.d.FS, s.d.DataDir)
	pairs := []struct {
		k string
		v *bool
	}{
		{"main_bots", input.MainBots},
		{"jev_filter", input.JevFilter},
		{"hosts", input.Hosts},
		{"other_bots", input.OtherBots},
		{"updates", input.Updates},
		{"reset_credits", input.ResetCredits},
		{"auth", input.Auth},
		{"quota", input.Quota},
		{"schedules", input.Schedules},
		{"ops", input.Ops},
		{"new_models", input.NewModels},
		{"suppress_when_desktop_active", input.SuppressWhenDesktopActive},
	}
	for _, pair := range pairs {
		if pair.v != nil {
			cur[pair.k] = *pair.v
		}
	}
	data, err := serdejson.Marshal(cur)
	if err != nil {
		return nil, upstreamErr(err)
	}
	if err := WritePrivate(ctx, s.d.FS, settingsPath(s.d.DataDir), data); err != nil {
		return nil, upstreamErr(err)
	}
	return cur, nil
}

type PresenceInput struct {
	ClientID string  `json:"client_id"`
	BotID    *string `json:"bot_id,omitempty" serde:"default"`
	Visible  bool    `json:"visible" serde:"default"`
	IdleSecs uint64  `json:"idle_secs" serde:"default"`
	Mobile   bool    `json:"mobile" serde:"default"`
}

func (s *Service) PostPresence(_ context.Context, p Principal, input PresenceInput) (map[string]any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	if len(input.ClientID) == 0 || len(input.ClientID) > 64 {
		return nil, badRequest("invalid_client_id")
	}
	s.RecordPresence(input.ClientID, Presence{
		BotID:    input.BotID,
		Visible:  input.Visible,
		IdleSecs: input.IdleSecs,
		Mobile:   input.Mobile,
		Received: s.d.Clock.MonoNow(),
	})
	return map[string]any{"ok": true}, nil
}
