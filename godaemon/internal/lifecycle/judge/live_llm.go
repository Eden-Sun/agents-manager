package judge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const maxJudgeReplyBytes = 1 << 20

type LiveLLM struct {
	Config ports.ConfigReader
	Keys   KeyReader
	HTTP   ports.APIHTTPPort
}

var _ ports.JudgeLLM = LiveLLM{}

func (LiveLLM) PortMode() ports.Mode { return ports.ModeLive }

func (l LiveLLM) Evaluate(ctx context.Context, req ports.JudgeRequest) (ports.JudgeResponse, error) {
	var empty ports.JudgeResponse
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	snap, err := l.Config.Snapshot(ctx)
	if err != nil {
		return empty, ports.NewPortError(ports.PortUnavailable, "judge configuration is unavailable")
	}
	cfg := snap.Judge
	key, err := l.Keys.ReadKey(ctx, cfg.KeyFile)
	if err != nil || key == "" {
		return empty, ports.NewPortError(ports.PortUnavailable, "judge key is unavailable")
	}
	timeout := time.Duration(min(cfg.TimeoutMS, uint64(math.MaxInt64/int64(time.Millisecond)))) * time.Millisecond
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(req.Body))
	if err != nil || (post.URL.Scheme != "https" && post.URL.Scheme != "http") || post.URL.Host == "" || post.URL.User != nil {
		return empty, ports.NewPortError(ports.PortInvalidInput, "invalid judge endpoint")
	}
	if host := post.URL.Hostname(); post.URL.Scheme == "http" {
		if strings.EqualFold(host, "localhost") {
			post.URL.Host = strings.Replace(post.URL.Host, host, "localhost", 1)
			post.Host = post.URL.Host
		} else if !net.ParseIP(host).IsLoopback() {
			return empty, ports.NewPortError(ports.PortInvalidInput, "invalid judge endpoint")
		}
	}
	post.Header.Set("Authorization", "Bearer "+key)
	post.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Transport: l.HTTP,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(post)
	if err != nil {
		return empty, judgeReadError(ctx, "judge request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return empty, ports.NewPortError(ports.PortFailed, fmt.Sprintf("judge returned HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJudgeReplyBytes+1))
	if err != nil || ctx.Err() != nil {
		return empty, judgeReadError(ctx, "judge response could not be read")
	}
	if len(body) > maxJudgeReplyBytes {
		return empty, ports.NewPortError(ports.PortFailed, "judge response exceeded the output limit")
	}
	if !json.Valid(body) {
		return empty, ports.NewPortError(ports.PortFailed, "judge response was not JSON")
	}
	return ports.JudgeResponse{Body: body}, nil
}

func judgeReadError(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ports.NewPortError(ports.PortFailed, message)
}
