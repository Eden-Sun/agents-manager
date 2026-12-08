package kinds

import (
	"fmt"
	"testing"
)

func TestAPIKindsAreTheTwoAPIBots(t *testing.T) {
	if !IsAPI("claude-api") || !IsAPI("openai-api") || IsAPI("claude") || IsAPI("") {
		t.Fatal("IsAPI must accept exactly claude-api and openai-api")
	}
	if want := fmt.Sprintf("('%s','%s')", ClaudeAPI, OpenAIAPI); APISQLList != want {
		t.Fatalf("APISQLList = %s, want %s", APISQLList, want)
	}
}
