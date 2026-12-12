package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	productionPort = "7788"
	servedByHeader = "X-AM-Served-By"
	tokenHeader    = "X-AM-Token"
	wrongToken     = "cutover-diff-wrong-token"
	maxBodyBytes   = 64 << 20
)

type base struct {
	host string
	port string
}

func parseBase(raw string) (base, error) {
	shape := errors.New("must look like http://127.0.0.1:<port>")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return base{}, shape
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return base{}, shape
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return base{}, errors.New("must be a loopback address")
	}
	return base{host: u.Host, port: strconv.FormatUint(port, 10)}, nil
}

func dialLoopbackOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("refused a non-loopback address")
	}
	return nil
}

type principal int

const (
	asUser principal = iota
	asNobody
	asWrongToken
)

type reply struct {
	status      int
	contentType string
	servedBy    string
	body        []byte
}

type client struct {
	base  base
	token string
	http  *http.Client
	sent  int
}

func newClient(b base, token string, timeout time.Duration) *client {
	dialer := &net.Dialer{Timeout: timeout, Control: dialLoopbackOnly}
	return &client{base: b, token: token, http: &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:              nil,
			DialContext:        dialer.DialContext,
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) get(ctx context.Context, p principal, path, query string) (reply, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+c.base.host, nil)
	if err != nil {
		return reply{}, "request_build"
	}
	req.URL = &url.URL{Scheme: "http", Host: c.base.host, Opaque: path, RawQuery: query}
	req.Header.Set("User-Agent", "cutover-diff")
	switch p {
	case asUser:
		req.Header.Set(tokenHeader, c.token)
	case asWrongToken:
		req.Header.Set(tokenHeader, wrongToken)
	case asNobody:
	}
	c.sent++
	res, err := c.http.Do(req)
	if err != nil {
		return reply{}, transportProblem(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBodyBytes+1))
	if err != nil {
		return reply{}, transportProblem(err)
	}
	if len(body) > maxBodyBytes {
		return reply{}, "body_too_large"
	}
	return reply{
		status:      res.StatusCode,
		contentType: strings.Join(res.Header.Values("Content-Type"), ", "),
		servedBy:    res.Header.Get(servedByHeader),
		body:        body,
	}, ""
}

func transportProblem(err error) string {
	var timeout net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return "connection_closed"
	}
	return "transport"
}
