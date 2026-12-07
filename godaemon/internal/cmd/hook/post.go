package hook

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	httpTimeout    = 2 * time.Second
	connectTimeout = 300 * time.Millisecond
	defaultPort    = 7788
)

type postError struct {
	code int
	msg  string
}

func (e *postError) Error() string {
	if e.code != 0 {
		return fmt.Sprintf("http %d", e.code)
	}
	return e.msg
}

func worthSpooling(status int) bool {
	return status != 409 && status != 410
}

func isChildPane(childOf string, set bool) bool {
	return set && strings.TrimSpace(childOf) != ""
}

func hookToken(arg string) string {
	if arg != "" {
		return arg
	}
	return os.Getenv("AM_HOOK_TOKEN")
}

func portFromEnv() int {
	if p, err := strconv.ParseUint(os.Getenv("AM_PORT"), 10, 16); err == nil {
		return int(p)
	}
	return defaultPort
}

func post(body []byte, provider, token string, port int, deadline time.Time) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return &postError{msg: "out of time budget"}
	}
	total := min(httpTimeout, remaining)
	client := &http.Client{
		Timeout:   total,
		Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: connectTimeout}).DialContext},
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/hook/%s", port, provider), bytes.NewReader(body))
	if err != nil {
		return &postError{msg: "request: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Bot-Token", token)
	resp, err := client.Do(req)
	if err != nil {
		return &postError{msg: "request: " + err.Error()}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return &postError{code: resp.StatusCode}
}
