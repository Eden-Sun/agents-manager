package main

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
)

func TestUpstreamOutageAlertIsOneKeyPerTurnAndNamesTheBot(t *testing.T) {
	retry, ok := classify.ParseUpstreamRetry("✻ 503 Facebook | Error · retrying in 15s · attempt 23/300")
	if !ok {
		t.Fatal("fixture row not parsed")
	}
	for _, kind := range []string{"claude", "muse-claude"} {
		bot := db.Bot{ID: "b1", Name: "muse-bot", Kind: kind}
		key, payload := upstreamOutageAlert(bot, "run1", "turn1", retry)
		if key != "ops_alert:daemon:upstream_api_outage:run1:turn1" {
			t.Errorf("key = %q", key)
		}
		if payload["reason"] != "upstream_api_outage" || payload["bot_id"] != "b1" || payload["kind"] != kind || payload["attempt"] != 23 || payload["status"] != 503 {
			t.Errorf("payload = %v", payload)
		}
		if detail, _ := payload["detail"].(string); !strings.Contains(detail, "503") || !strings.Contains(detail, "23／300") {
			t.Errorf("detail = %q", detail)
		}
	}
}
