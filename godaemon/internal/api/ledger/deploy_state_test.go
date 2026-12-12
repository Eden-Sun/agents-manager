package ledger

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	store "github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type ledgerDeployFence struct{}

func (ledgerDeployFence) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 7}, nil
}

func TestLedgerListOmitsUnknownDeployStateAndReportsAncestry(t *testing.T) {
	_, conn := testdb.Fresh(t, `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/repo','fixture','t');
INSERT INTO ledger_items(id,project_id,code_no,ordinal,title,status,deliverable,created_at,updated_at)
VALUES('answer','p',1,0,'fixture','answered','commit 123abcd','t','t');`)
	const verify = "exec env GIT_TERMINAL_PROMPT=0 git -C '/repo' 'rev-parse' '--verify' '--quiet' '123abcd^{commit}'"
	const ancestry = "exec env GIT_TERMINAL_PROMPT=0 git -C '/repo' 'merge-base' '--is-ancestor' '123abcd0000' 'aabbccdd0000'"
	for _, tc := range []struct {
		name, liveSHA, want string
		verify, ancestry    ports.ExecResult
		calls               []string
	}{
		{name: "unknown_build"},
		{name: "unknown_commit", liveSHA: "aabbccdd0000", verify: ports.ExecResult{ExitCode: 1}, calls: []string{verify}},
		{name: "live", liveSHA: "aabbccdd0000", want: "live", verify: ports.ExecResult{Stdout: "123abcd0000\n"}, calls: []string{verify, ancestry}},
		{name: "pending", liveSHA: "aabbccdd0000", want: "pending", verify: ports.ExecResult{Stdout: "123abcd0000\n"}, ancestry: ports.ExecResult{ExitCode: 1}, calls: []string{verify, ancestry}},
		{name: "git_failed", liveSHA: "aabbccdd0000", verify: ports.ExecResult{Stdout: "123abcd0000\n"}, ancestry: ports.ExecResult{ExitCode: 128}, calls: []string{verify, ancestry}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := portstest.NewCallLog()
			exec := portstest.NewFakeHostExecPort(log)
			exec.SetExecResult(verify, tc.verify)
			exec.SetExecResult(ancestry, tc.ancestry)
			fs := portstest.NewFakeLocalFS(nil)
			fs.Mkdir("/repo/.git")
			fs.Seed("/repo/daemon/Cargo.toml", nil, 0600)
			if !ConfigureDeploy(&store.Deploy{
				FS: fs, Exec: exec, Hosts: ledgerDeployFence{}, Exe: "/repo/daemon/target/bin",
				LiveSHA: func(context.Context) (string, bool) { return tc.liveSHA, tc.liveSHA != "" },
			}) {
				t.Fatal("deploy fixture did not configure")
			}
			t.Cleanup(ResetDeploy)
			body, err := listBody(t.Context(), conn, auth.Principal{Kind: auth.User}, "p", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(body)
			var got struct{ Items []map[string]any }
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &got); err != nil || len(got.Items) != 1 {
				t.Fatalf("list = %s (%v)", raw, err)
			}
			if state, present := got.Items[0]["deploy_state"]; present != (tc.want != "") || present && state != tc.want {
				t.Fatalf("deploy_state = %v (present %v), want %q", state, present, tc.want)
			}
			var calls []string
			for _, entry := range log.Snapshot() {
				if entry.Detail["host"] != "local" {
					t.Fatalf("git call on wrong host: %+v", entry)
				}
				calls = append(calls, entry.Detail["cmd"].(string))
			}
			if !reflect.DeepEqual(calls, tc.calls) {
				t.Fatalf("git calls = %v, want %v", calls, tc.calls)
			}
		})
	}
}
