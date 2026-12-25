package projection

import "testing"

func TestABotOnTheVoiceLoginIsNeverOpenForDispatch(t *testing.T) {
	e := newEnv(t)
	e.write("[server]\nlisten = '127.0.0.1:7788'\n\n[[identities]]\nname = 'voice'\nkind = 'claude'\n[identities.env]\nALSA_CONFIG_PATH = '~/.config/agents-manager/voice-call/asound.conf'\n\n[[identities]]\nname = 'work'\nkind = 'claude'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\n\n[[projects.bots]]\nid = 'b1'\nname = 'caller'\nkind = 'claude'\nidentity = 'voice'\nmanager_use = true\n\n[[projects.bots]]\nid = 'b2'\nname = 'worker'\nkind = 'claude'\nidentity = 'work'\n")
	if err := e.project(e.load()); err != nil {
		t.Fatal(err)
	}
	if got := flat(e.rows("SELECT id, manager_use FROM bots ORDER BY id")); got != "b1|0;b2|1" && got != "b1|0,b2|1" && got != "b1|0\nb2|1" {
		t.Fatal(got)
	}
}
