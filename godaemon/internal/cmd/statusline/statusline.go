package statusline

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	totalBudget    = 1900 * time.Millisecond
	stdinBudget    = 600 * time.Millisecond
	connectTimeout = 300 * time.Millisecond
	maxPayload     = 1024 * 1024
	defaultPort    = 7788
)

type config struct {
	bot   string
	token string
	port  int
}

func init() {
	cli.Register("statusline", Run)
}

func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) (code int) {
	if !supported {
		fmt.Fprintln(stderr, "unsupported_on_windows: statusline command")
		return 1
	}
	cfg, rc, ok := parseArgs(args, stderr)
	if !ok {
		return rc
	}
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "agents-managerd statusline: panic: %v\n", r)
		}
		code = 0
	}()
	inner(cfg, stdin, stdout, stderr)
	return 0
}

func parseArgs(args []string, stderr io.Writer) (config, int, bool) {
	fs := flag.NewFlagSet("statusline", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c config
	fs.StringVar(&c.bot, "bot", "", "")
	fs.StringVar(&c.token, "token", "", "")
	fs.IntVar(&c.port, "port", defaultPort, "")
	fs.String("data-dir", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, 0, false
		}
		return c, 2, false
	}
	var hasBot bool
	fs.Visit(func(f *flag.Flag) { hasBot = hasBot || f.Name == "bot" })
	switch {
	case !hasBot:
		fmt.Fprintln(stderr, "statusline: the following required argument was not provided: --bot")
	case fs.NArg() > 0:
		fmt.Fprintf(stderr, "statusline: unexpected argument %q\n", fs.Arg(0))
	case c.port < 0 || c.port > 65535:
		fmt.Fprintf(stderr, "statusline: invalid value %d for --port (0-65535)\n", c.port)
	default:
		return c, 0, true
	}
	return c, 2, false
}

func inner(cfg config, stdin io.Reader, stdout, stderr io.Writer) {
	deadline := time.Now().Add(totalBudget)
	input, truncated := readStdinCapped(stdin, stdinBudget)

	var statusLine string
	if cmd, ok := userStatuslineCommand(); ok {
		statusLine, _ = relayUserCommand(cmd, input, deadline, stdout, stderr)
	}

	payload, ok := slimPayload(input, statusLine)
	if truncated || !ok {
		return
	}
	body, err := json.Marshal(map[string]any{
		"bot_id":      cfg.bot,
		"provider":    "claude",
		"payload":     payload,
		"received_at": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"truncated":   false,
	})
	if err != nil {
		return
	}
	port := cfg.port
	if port == 0 {
		port = portFromEnv()
	}
	token := hookToken(cfg.token)

	done := make(chan struct{})
	go func() {
		defer gosafe.Recover("statusline.inner")
		post(body, token, port, deadline)
		close(done)
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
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

func post(body []byte, token string, port int, deadline time.Time) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	client := &http.Client{
		Timeout:   remaining,
		Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: connectTimeout}).DialContext},
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/hook/claude", port), bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Bot-Token", token)
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

func readStdinCapped(r io.Reader, budget time.Duration) (string, bool) {
	type result struct {
		input     string
		truncated bool
	}
	ch := make(chan result, 1)
	go func() {
		defer gosafe.Recover("statusline.readStdinCapped")
		buf, truncated, err := readCapped(r, maxPayload)
		if err != nil {
			ch <- result{}
			return
		}
		ch <- result{input: lossyUTF8(buf), truncated: truncated}
	}()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.input, res.truncated
	case <-timer.C:
		return "", false
	}
}

func readCapped(r io.Reader, limit int) ([]byte, bool, error) {
	buf, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, false, err
	}
	if len(buf) <= limit {
		return buf, false, nil
	}
	return trimIncompleteTail(buf[:limit]), true, nil
}

func trimIncompleteTail(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	i := 0
	for i < len(b) {
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size == 1 {
			break
		}
		i += size
	}
	if !utf8.FullRune(b[i:]) {
		return b[:i]
	}
	return b
}

func lossyUTF8(b []byte) string {
	out := make([]byte, 0, len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r != utf8.RuneError || size != 1 {
			out = append(out, b[:size]...)
			b = b[size:]
			continue
		}
		out = utf8.AppendRune(out, utf8.RuneError)
		b = b[invalidSubpartLen(b):]
	}
	return string(out)
}

func invalidSubpartLen(b []byte) int {
	var need int
	switch c := b[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 2
	case c >= 0xE0 && c <= 0xEF:
		need = 3
	case c >= 0xF0 && c <= 0xF4:
		need = 4
	default:
		return 1
	}
	n := 1
	for n < need && n < len(b) {
		lo, hi := byte(0x80), byte(0xBF)
		if n == 1 {
			switch b[0] {
			case 0xE0:
				lo = 0xA0
			case 0xED:
				hi = 0x9F
			case 0xF0:
				lo = 0x90
			case 0xF4:
				hi = 0x8F
			}
		}
		if b[n] < lo || b[n] > hi {
			break
		}
		n++
	}
	return n
}
