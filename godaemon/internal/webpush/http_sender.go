package webpush

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	SendTimeout       = 15 * time.Second
	BroadcastTimeout  = 60 * time.Second
	defaultPushTTL    = "86400"
	defaultPushUrgent = "high"
	maxErrorBodyBytes = 64 * 1024
)

type SendOutcomeKind int

const (
	OutcomeSent SendOutcomeKind = iota
	OutcomeGone
	OutcomeFailed
)

type SendOutcome struct {
	Kind   SendOutcomeKind
	Reason string
}

type HTTPSender struct {
	client *http.Client
}

var _ ports.PushHTTPClient = (*HTTPSender)(nil)

func NewHTTPSender(client *http.Client) *HTTPSender {
	if client == nil {
		client = &http.Client{Timeout: SendTimeout}
	}
	return &HTTPSender{client: client}
}

func (s *HTTPSender) PortMode() ports.Mode { return ports.ModeLive }

func (s *HTTPSender) PostPush(ctx context.Context, req ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = SendTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, req.Endpoint, bytes.NewReader(req.Body))
	if err != nil {
		return ports.PushHTTPResponse{}, err
	}
	httpReq.Header.Set("Authorization", req.Authorization)
	httpReq.Header.Set("Content-Encoding", req.ContentEncoding)
	httpReq.Header.Set("Content-Type", req.ContentType)
	httpReq.Header.Set("TTL", req.TTL)
	httpReq.Header.Set("Urgency", req.Urgency)
	resp, err := s.client.Do(httpReq)
	if err != nil {
		return ports.PushHTTPResponse{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	return ports.PushHTTPResponse{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Body:       string(body),
	}, nil
}

func sendViaHTTP(ctx context.Context, httpClient ports.PushHTTPClient, sk *ecdsa.PrivateKey, configuredSubject string, sub Subscription, payload []byte, nowSecs uint64) SendOutcome {
	ua, err := b64URL.DecodeString(strings.TrimRight(sub.P256dh, "="))
	if err != nil {
		return SendOutcome{Kind: OutcomeFailed, Reason: transportErrReason(err)}
	}
	auth, err := b64URL.DecodeString(strings.TrimRight(sub.Auth, "="))
	if err != nil {
		return SendOutcome{Kind: OutcomeFailed, Reason: transportErrReason(err)}
	}
	origin := ""
	if sub.Origin != nil {
		origin = *sub.Origin
	}
	authz, err := VAPIDHeader(sk, sub.Endpoint, PickSubject(configuredSubject, origin), nowSecs)
	if err != nil {
		return SendOutcome{Kind: OutcomeFailed, Reason: transportErrReason(err)}
	}
	body, err := Encrypt(ua, auth, payload)
	if err != nil {
		return SendOutcome{Kind: OutcomeFailed, Reason: transportErrReason(err)}
	}
	resp, err := httpClient.PostPush(ctx, ports.PushHTTPRequest{
		Endpoint:        sub.Endpoint,
		Authorization:   authz,
		ContentEncoding: "aes128gcm",
		ContentType:     "application/octet-stream",
		TTL:             defaultPushTTL,
		Urgency:         defaultPushUrgent,
		Body:            body,
		Timeout:         SendTimeout,
	})
	if err != nil {
		return SendOutcome{Kind: OutcomeFailed, Reason: transportErrReason(err)}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return SendOutcome{Kind: OutcomeSent}
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return SendOutcome{Kind: OutcomeGone}
	}
	status := resp.Status
	if status == "" {
		status = fmt.Sprintf("%d", resp.StatusCode)
	}
	reason := ExtractReason(resp.Body)
	if reason == "" {
		return SendOutcome{Kind: OutcomeFailed, Reason: fmt.Sprintf("push service answered %s", status)}
	}
	return SendOutcome{Kind: OutcomeFailed, Reason: fmt.Sprintf("push service answered %s: %s", status, reason)}
}

func transportErrReason(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err.Error()
	}
	return err.Error()
}
