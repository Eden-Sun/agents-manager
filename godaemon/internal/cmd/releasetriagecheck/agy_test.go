package releasetriagecheck

import (
	"encoding/json"
	"strings"
	"testing"
)

var testSHAOK = strings.Repeat("a1", 64)

const (
	testAgyURLOK = "https://storage.googleapis.com/antigravity-public/antigravity-cli/x.tgz"
)

func manifestJSON(version, url, sha string) string {
	b, _ := json.Marshal(map[string]string{"version": version, "url": url, "sha512": sha})
	return string(b)
}

func TestTheOfficialManifestShapeIsAcceptedAndAnythingElseIsNot(t *testing.T) {
	m, err := parseManifest(manifestJSON("1.3.0", testAgyURLOK, testSHAOK))
	if err != nil || m.Version != "1.3.0" || m.URL != testAgyURLOK || m.SHA512 != testSHAOK {
		t.Fatalf("manifest = %+v %v", m, err)
	}
	upper, err := parseManifest(manifestJSON("1.3.0", testAgyURLOK, strings.ToUpper(testSHAOK)))
	if err != nil || upper.SHA512 != testSHAOK {
		t.Fatalf("sha512 must compare lowercase: %+v %v", upper, err)
	}
	bad := func(version, url, sha string) string {
		_, err := parseManifest(manifestJSON(version, url, sha))
		if err == nil {
			t.Fatalf("accepted version=%q url=%q", version, url)
		}
		return err.Error()
	}
	if !strings.Contains(bad("1.3.0", "https://evil.example/agy.tar.gz", testSHAOK), "url") {
		t.Fatal("evil host accepted")
	}
	if !strings.Contains(bad("1.3.0", "http://storage.googleapis.com/antigravity-public/antigravity-cli/x.tgz", testSHAOK), "url") {
		t.Fatal("http scheme accepted")
	}
	for _, evil := range []string{"x'; rm -rf ~; '", "x y", "x;y", "x$(id)", "x`id`", "x\ny"} {
		if !strings.Contains(bad("1.3.0", agyDownloadPrefix+evil, testSHAOK), "url") {
			t.Fatalf("url %q accepted", evil)
		}
		if !strings.Contains(bad(evil, testAgyURLOK, testSHAOK), "version") {
			t.Fatalf("version %q accepted", evil)
		}
	}
	if !strings.Contains(bad("1.3.0", testAgyURLOK, "abc"), "sha512") {
		t.Fatal("short sha accepted")
	}
	if !strings.Contains(bad("1.3.0", testAgyURLOK, strings.Repeat("z", 128)), "sha512") {
		t.Fatal("non-hex sha accepted")
	}
	if _, err := parseManifest("not json"); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("not json: %v", err)
	}
	if _, err := parseManifest("{}"); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("empty object: %v", err)
	}
}

func TestAgyLatestIsTheSmallestReferencePlatformVersion(t *testing.T) {
	h := newFakeHTTP(map[string]route{
		agyManifestBase + "/linux_amd64.json":  ok(manifestJSON("1.4.6", testAgyURLOK, testSHAOK)),
		agyManifestBase + "/darwin_arm64.json": ok(manifestJSON("1.4.5", testAgyURLOK, testSHAOK)),
	})
	v, err := latestAgyVersion(h)
	if err != nil || v != "1.4.5" {
		t.Fatalf("latest = %s %v", v, err)
	}
}

func TestAgyLatestFailsOnlyWhenEveryPlatformFails(t *testing.T) {
	h := newFakeHTTP(map[string]route{agyManifestBase + "/linux_amd64.json": ok(manifestJSON("1.4.6", testAgyURLOK, testSHAOK))})
	v, err := latestAgyVersion(h)
	if err != nil || v != "1.4.6" {
		t.Fatalf("one good platform must answer: %s %v", v, err)
	}
	if _, err := latestAgyVersion(newFakeHTTP(nil)); err == nil || !strings.Contains(err.Error(), "linux_amd64") {
		t.Fatalf("all-failed err = %v", err)
	}
}
