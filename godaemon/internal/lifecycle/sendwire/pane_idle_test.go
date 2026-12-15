package sendwire

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAgentIdleNormalizesDoneToIdle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status herdr.AgentStatus
		set    bool
		want   bool
	}{
		{"idle", herdr.StatusIdle, true, true},
		{"done", herdr.StatusDone, true, true},
		{"working", herdr.StatusWorking, true, false},
		{"blocked", herdr.StatusBlocked, true, false},
		{"nil agent", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "")
			client, err := e.w.clientForRun(testCtx, e.run(t))
			if err != nil {
				t.Fatal(err)
			}
			if tc.set {
				e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", Status: string(tc.status)})
			}
			got, err := client.agentIdle(testCtx, "pane")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("agentIdle = %v, want %v", got, tc.want)
			}
		})
	}
}
