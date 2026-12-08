package contract

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type Case struct {
	Method    string `json:"method"`
	Path      string `json:"path"`
	Principal string `json:"principal"`
	Expect    string `json:"expect"`
	Target    string `json:"target"`
	Body      string `json:"body"`
	Upgrade   bool   `json:"upgrade"`
}

type Target struct {
	BaseURL   string `json:"base_url"`
	BotA      string `json:"bot_a"`
	BotAToken string `json:"bot_a_token"`
	BotB      string `json:"bot_b"`
	ProjectB  string `json:"project_b"`
	UIToken   string `json:"ui_token"`

	DataDir    string `json:"data_dir"`
	ChildSpawn string `json:"child_spawn"`
	ChildToken string `json:"child_token"`
	ChildID    string `json:"child_id"`
	Home       string `json:"home"`
}

func readJSON(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func LoadCases(path string) ([]Case, error) {
	var cases []Case
	err := readJSON(path, &cases)
	return cases, err
}

func LoadTarget(path string) (Target, error) {
	var target Target
	err := readJSON(path, &target)
	return target, err
}

func Matches(expect string, status int, body string) (bool, error) {
	var reply struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(body), &reply)
	if status == http.StatusMethodNotAllowed && expect != "not_forbidden" {
		return false, nil
	}
	denied := status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
	switch expect {
	case "allow":
		return !denied, nil
	case "forbidden":
		return status == http.StatusForbidden, nil
	case "user_only", "role_required":
		return status == http.StatusForbidden && reply.Reason == expect, nil
	case "unauthorized":
		return status == http.StatusUnauthorized, nil
	case "not_found":
		return status == http.StatusNotFound, nil
	case "allow_or_not_found":
		return !denied || status == http.StatusNotFound, nil
	case "not_forbidden":
		return status != http.StatusUnauthorized && status != http.StatusForbidden, nil
	}
	return false, fmt.Errorf("unknown expect %q", expect)
}

func request(target Target, c Case) (*http.Request, error) {
	fill := strings.NewReplacer("$BOT_A", target.BotA, "$BOT_B", target.BotB, "$PROJECT_B", target.ProjectB)
	req, err := http.NewRequest(c.Method, target.BaseURL+fill.Replace(c.Target), strings.NewReader(fill.Replace(c.Body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	switch c.Principal {
	case "bot":
		req.Header.Set("X-AM-Bot-Id", target.BotA)
		req.Header.Set("X-AM-Bot-Token", target.BotAToken)
	case "user":
		req.Header.Set("X-AM-Token", target.UIToken)
	case "child":
		req.Header.Set("X-AM-Child-Spawn-Id", target.ChildSpawn)
		req.Header.Set("X-AM-Child-Token", target.ChildToken)
	case "none":
	default:
		return nil, fmt.Errorf("unknown principal %q", c.Principal)
	}
	if c.Upgrade {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	}
	return req, nil
}

func probe(client *http.Client, target Target, c Case) (string, error) {
	req, err := request(target, c)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var body []byte
	if res.StatusCode == http.StatusForbidden {
		if body, err = io.ReadAll(io.LimitReader(res.Body, 1<<16)); err != nil {
			return "", err
		}
	}
	ok, err := Matches(c.Expect, res.StatusCode, string(body))
	if err != nil || ok {
		return "", err
	}
	return fmt.Sprintf("%s %s %s: want %s, got %d %s", c.Principal, c.Method, c.Path, c.Expect, res.StatusCode, body), nil
}

func Run(target Target, cases []Case) ([]string, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	var misses []string
	for _, c := range cases {
		miss, err := probe(client, target, c)
		if err != nil {
			return misses, fmt.Errorf("%s %s %s: %w", c.Principal, c.Method, c.Path, err)
		}
		if miss != "" {
			misses = append(misses, miss)
		}
	}
	return misses, nil
}
