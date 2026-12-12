package agyinstall

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func manifestJSON(t *testing.T, version, url, sha string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"version": version, "url": url, "sha512": sha})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheOfficialManifestShapeIsAcceptedAndAnythingElseIsNot(t *testing.T) {
	okURL := downloadPrefix + "antigravity-1.3.0.tgz"
	m, err := ParseManifest(manifestJSON(t, "1.3.0", okURL, installTestSHA))
	if err != nil || m.Version != "1.3.0" || m.URL != okURL || m.SHA512 != installTestSHA {
		t.Fatalf("the official shape must parse as-is: %+v %v", m, err)
	}
	upper, err := ParseManifest(manifestJSON(t, "1.3.0", okURL, strings.ToUpper(installTestSHA)))
	if err != nil || upper.SHA512 != installTestSHA {
		t.Fatalf("sha512 is compared lowercase: %+v %v", upper, err)
	}

	bad := []struct{ name, raw, want string }{
		{"not on the official bucket", manifestJSON(t, "1.3.0", "https://evil.example/agy.tgz", installTestSHA), "url"},
		{"plain http", manifestJSON(t, "1.3.0", "http://storage.googleapis.com/antigravity-public/antigravity-cli/x.tgz", installTestSHA), "url"},
		{"url with a quote and a command", manifestJSON(t, "1.3.0", downloadPrefix+"x'; rm -rf ~; '", installTestSHA), "url"},
		{"url with a space", manifestJSON(t, "1.3.0", downloadPrefix+"x y", installTestSHA), "url"},
		{"url with a semicolon", manifestJSON(t, "1.3.0", downloadPrefix+"x;y", installTestSHA), "url"},
		{"url with command substitution", manifestJSON(t, "1.3.0", downloadPrefix+"x$(id)", installTestSHA), "url"},
		{"url with backticks", manifestJSON(t, "1.3.0", downloadPrefix+"x`id`", installTestSHA), "url"},
		{"url with a newline", manifestJSON(t, "1.3.0", downloadPrefix+"x\ny", installTestSHA), "url"},
		{"version with a command substitution", manifestJSON(t, "x$(id)", okURL, installTestSHA), "version"},
		{"version with a semicolon", manifestJSON(t, "1.3.0;id", okURL, installTestSHA), "version"},
		{"version starting with a letter", manifestJSON(t, "v1.3.0", okURL, installTestSHA), "version"},
		{"short sha512", manifestJSON(t, "1.3.0", okURL, "abc"), "sha512"},
		{"sha512 with non-hex", manifestJSON(t, "1.3.0", okURL, strings.Repeat("z", 128)), "sha512"},
		{"not json", "not json", "JSON"},
		{"empty object", "{}", "version"},
	}
	for _, c := range bad {
		if _, err := ParseManifest(c.raw); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want a refusal naming %q", c.name, err, c.want)
		}
	}
}

func TestARefusedManifestNeverReachesAnyScript(t *testing.T) {
	svc, env, _, _ := newInstallFixture(t, 100)
	env.manifest = manifestJSON(t, "1.3.0", "https://evil.example/agy.tgz", installTestSHA)
	_, err := svc.Install(context.Background(), installTestHost+"-manifest")
	requireFailedInstall(t, err, "manifest_invalid")
	if len(env.scripts) != 1 || env.scripts[0] != PlatformProbeSh {
		t.Fatalf("a refused manifest may only lead to the platform probe, ran %d scripts", len(env.scripts))
	}
}
