package main

import (
	"context"
	"testing"
)

func TestTheProjectlessPreviewMarksABotRunningAnotherTier(t *testing.T) {
	c := shadowCoreWithConfig(t, "")
	l12Exec(t, c, `
INSERT INTO projects (id,path,label,host,mode,created_at) VALUES ('p','/p','p','local','expert','t');
INSERT INTO bots (id,project_id,name,kind,role,model,hook_token,created_at) VALUES ('turbo','p','turbo','claude','executor','claude-haiku-5-5','tk','t');
INSERT INTO runs (id,bot_id,state,agent_status,herdr_session,started_at,runtime_model) VALUES ('r','turbo','running','idle','default','t','claude-fable-5-2');
`)
	got, err := c.pickExecutors(context.Background())
	if err != nil || len(got) != 1 || !got[0].OffTier {
		t.Fatalf("%+v %v", got, err)
	}
}
