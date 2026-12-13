package hook

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestEveryAgyPreToolUseAnswerIsSilentOrAnExplicitAllowOrDeny(t *testing.T) {
	data := freshDataDir(t)
	cases := []struct {
		payload string
		deny    bool
	}{
		{`{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"kill -9 -1"}}}`, true},
		{`{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"pkill -f claude"}}}`, true},
		{"\uFEFF" + `{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"pkill -f claude"}}}`, true},
		{`{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"ls -la"}}}`, false},
		{`{"conversationId":"c","toolCall":{"name":"manage_task","args":{"Action":"list"}}}`, false},
		{`{"conversationId":"c","toolCall":{"name":"call_mcp_tool","args":{}}}`, false},
		{`{}`, false},
		{`not json`, false},
	}
	for _, c := range cases {
		payload := c.payload
		var stdout, stderr bytes.Buffer
		inner(Args{Provider: "agy", Bot: "b1", Token: "t", Port: 1, DataDir: data, Event: "PreToolUse", PayloadArg: &payload}, strings.NewReader(""), &stdout, &stderr)
		out := strings.TrimSpace(stdout.String())
		if out == "" {
			if c.deny {
				t.Fatalf("%s: a denial must be printed", c.payload)
			}
			continue
		}
		if strings.Contains(out, "\n") {
			t.Fatalf("%s: one decision line, got %q", c.payload, out)
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("%s: %q: %v", c.payload, out, err)
		}
		decision, _ := v["decision"].(string)
		want := "allow"
		if c.deny {
			want = "deny"
		}
		if decision != want {
			t.Fatalf("%s: agy 1.5.30 treats a reply without decision as allow, so every answer names it: %q", c.payload, out)
		}
	}
}
