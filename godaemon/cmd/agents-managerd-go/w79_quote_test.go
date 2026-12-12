package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type w79Prompt struct {
	apicore.Prompter
	got []string
}

func (p *w79Prompt) PromptFromAPI(_ context.Context, bot, text, crid string, _ []string, relay prompt.RelaySrc, _ bool, _ *string) (ports.PromptOut, error) {
	p.got = append(p.got, bot, text, crid)
	if relay.ReplyJSON != nil {
		p.got = append(p.got, *relay.ReplyJSON)
	}
	return ports.PromptOut{}, nil
}

func TestWiredReplyQuoteSeparatesConfigReadFailureFromInvalidZone(t *testing.T) {
	w := l12Core(t, "INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES('quote','c','assistant','test first','web','2000-01-02T20:03:00Z');")
	reader := portstest.NewFakeConfigReader(ports.ConfigSnapshot{Agents: ports.AgentsConfig{UserTimeZone: "Mars/Olympus"}})
	w.rt.ConfigReader = reader
	prompts := &w79Prompt{}
	rt := w.api.runtime
	rt.Prompt = prompts
	if err := apicore.Configure(rt); err != nil {
		t.Fatal(err)
	}

	h := w7Handler(t, w.core)
	call := func(id string) *httptest.ResponseRecorder {
		return w7Call(h, http.MethodPost, "/api/bots/b/prompt", `{"text":"yes","client_request_id":"`+id+`","reply_quote":{"message_id":"quote","quote":"test first"}}`)
	}
	reader.SetError(errors.New("cannot read config"))
	body := w7JSON(t, call("unreadable"), http.StatusBadGateway)
	if body["error"] != "upstream" || body["message"] != "cannot read config" || len(prompts.got) != 0 {
		t.Fatalf("unreadable configuration reached delivery or lost its error: %v %v", body, prompts.got)
	}
	reader.SetError(nil)
	w7JSON(t, call("invalid-zone"), http.StatusOK)
	want := []string{"b", "yes", "invalid-zone", `{"message_id":"quote","who":"assistant","when":"2000-01-03 04:03","quote":"test first"}`}
	if !reflect.DeepEqual(prompts.got, want) {
		t.Fatalf("quote = %q, want %q", prompts.got, want)
	}
}
