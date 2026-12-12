package nativeprompt

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
)

func TestMapErrorKeepsEveryRuntimeKindAndItsFields(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		in   error
		want prompt.APIPromptError
	}{
		"refused":       {&runtime.PromptError{Kind: runtime.PromptRefused, Reason: "attachment too large"}, prompt.APIPromptError{Kind: prompt.APIPromptRefused, Reason: "attachment too large"}},
		"model changed": {fmt.Errorf("wrapped: %w", &runtime.PromptError{Kind: runtime.PromptModelChanged, From: "a", To: "b"}), prompt.APIPromptError{Kind: prompt.APIPromptModelChanged, From: "a", To: "b"}},
		"unconfirmed":   {&runtime.PromptError{Kind: runtime.PromptUnconfirmed, Reason: "dropped"}, prompt.APIPromptError{Kind: prompt.APIPromptUnconfirmed}},
		"foreign error": {errors.New("disk"), prompt.APIPromptError{Kind: prompt.APIPromptUnconfirmed}},
	} {
		if got := mapError(c.in); *got != c.want {
			t.Fatal(name, *got)
		}
	}
}

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	t.Parallel()
	redactguard.Check(t, ".", []redactguard.Entry{redactguard.Of[PromptAPI]("PromptAPI")})
}
