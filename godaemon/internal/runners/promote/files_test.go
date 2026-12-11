package promote

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCwdKeyReplacesEveryNonAlnum(t *testing.T) {
	if got := CwdKey("/home/u/my.proj_x-1"); got != "-home-u-my-proj-x-1" {
		t.Fatal(got)
	}
	if got := CwdKey("/tmp/專案"); got != "-tmp---" {
		t.Fatal(got)
	}
}

func TestConfigDirOfUsesTrimmedEnvOrDefault(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got, ok := ConfigDirOf(map[string]string{}); !ok || got != home+"/.claude" {
		t.Fatal(got)
	}
	if got, ok := ConfigDirOf(map[string]string{"CLAUDE_CONFIG_DIR": "  "}); !ok || got != home+"/.claude" {
		t.Fatal(got)
	}
	if got, ok := ConfigDirOf(map[string]string{"CLAUDE_CONFIG_DIR": " /x/cc1 "}); !ok || got != "/x/cc1" {
		t.Fatal(got)
	}
}

func TestValidateCompleteTranscript(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]bool{
		"":                           false,
		"{\"a\":1}\n":                true,
		"{\"a\":1}\r\n\n{\"b\":2}\n": true,
		"{\"a\":1}\n{\"b\":":         false,
		"{\"a\":1}\n{\"b\"\n":        false,
		"{\"a\":1}":                  false,
	}
	i := 0
	for body, ok := range cases {
		p := filepath.Join(dir, "t"+string(rune('a'+i))+".jsonl")
		i++
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		err = ValidateCompleteTranscript(f)
		f.Close()
		if (err == nil) != ok {
			t.Errorf("%q: err=%v want ok=%v", body, err, ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidData) {
			t.Errorf("%q: not invalid data: %v", body, err)
		}
	}
}

func TestFileVersionChangesWithContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(p)
	defer f.Close()
	before, err := FileVersionOf(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}\n{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, _ := FileVersionOf(f)
	if before == after || before.Identity != after.Identity {
		t.Fatalf("%+v %+v", before, after)
	}
}

func TestUserBotCfgCarriesChildSettingsNotArgs(t *testing.T) {
	ident := "cc1"
	eff := "high"
	c := UserBotCfg(Child{Identity: &ident, AutoApprove: 1, Env: map[string]string{"K": "V"}}, "01N", "n", nil, &eff)
	if c.Kind != "claude" || !c.ManagerUse || !c.InjectHooks || c.Autostart || !c.AutoApprove || len(c.Args) != 0 || *c.ID != "01N" || *c.Identity != "cc1" || *c.Effort != "high" || c.Model != nil {
		t.Fatalf("%+v", c)
	}
}
