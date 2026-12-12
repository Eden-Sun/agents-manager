package ghauth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeIsRegisteredWithTheRedactionGuard(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[Service]("Service"),
		redactguard.Of[Deps]("Deps"),
		redactguard.Exempt[Account]("Account", "login name and active flags; not a credential"),
		redactguard.Exempt[Status]("Status", "login names, path and flags; not a credential"),
		redactguard.Exempt[LoginMode]("LoginMode", "one of four mode words; not a credential"),
		redactguard.Exempt[Hosts]("Hosts", "interface; holds no data of its own"),
	})
}

func TestCredentialTypesNeverPrintTheirTokenThroughAnySurface(t *testing.T) {
	const token = "ghp_SECRETVALUE123"
	sec := secret{value: token}
	cases := map[string]any{
		"secret":       sec,
		"*secret":      &sec,
		"*session":     &session{deviceCode: sec, userCode: "ABCD-EFGH"},
		"deviceStart":  deviceStart{deviceCode: sec, userCode: "ABCD-EFGH"},
		"*deviceStart": &deviceStart{deviceCode: sec},
		"tokenPoll":    tokenPoll{kind: pollToken, token: sec},
		"*tokenPoll":   &tokenPoll{kind: pollToken, token: sec},
	}
	for name, x := range cases {
		var jsonBuf, textBuf bytes.Buffer
		slog.New(slog.NewJSONHandler(&jsonBuf, nil)).Info("guard", "x", x)
		slog.New(slog.NewTextHandler(&textBuf, nil)).Info("guard", "x", x)
		surfaces := map[string]string{
			"%v":     fmt.Sprintf("%v", x),
			"%+v":    fmt.Sprintf("%+v", x),
			"%#v":    fmt.Sprintf("%#v", x),
			"%s":     fmt.Sprintf("%s", x),
			"slog":   jsonBuf.String(),
			"slogTx": textBuf.String(),
		}
		if b, err := json.Marshal(x); err == nil {
			surfaces["json"] = string(b)
		}
		for surface, text := range surfaces {
			if strings.Contains(text, token) {
				t.Errorf("%s leaked the token through %s: %s", name, surface, text)
			}
		}
	}
}
