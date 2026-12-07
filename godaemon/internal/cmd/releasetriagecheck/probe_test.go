package releasetriagecheck

import (
	"strings"
	"testing"
)

func TestAnInstalledVersionIsReadFromTheClisOwnLineNotABanner(t *testing.T) {
	r := &fakeRunner{out: "Ubuntu 22.04.3 LTS\nAM_VER=2.1.288 (Claude Code)\n"}
	v, err := installedVersion(r, "claude")
	if err != nil || v != "2.1.288" {
		t.Fatalf("installed = %q %v", v, err)
	}
}

func TestABannerWithoutTheClisVersionLineIsNotAVersion(t *testing.T) {
	r := &fakeRunner{out: "Ubuntu 22.04.3 LTS\n"}
	if _, err := installedVersion(r, "claude"); err == nil {
		t.Fatal("banner accepted as a version")
	}
}

func TestInstalledVersionReportsAProbeTimeout(t *testing.T) {
	r := &fakeRunner{err: errProbeTimeout}
	if _, err := installedVersion(r, "codex"); err == nil || !strings.Contains(err.Error(), "`codex --version` timed out") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginProbeScriptBlanksUnsafeNames(t *testing.T) {
	if s := loginAbsSh("claude;rm -rf ~"); strings.Contains(s, "rm -rf") || !strings.Contains(s, `command -v ""`) {
		t.Fatalf("unsafe name leaked into the probe: %s", s)
	}
	if s := loginAbsSh("herdr"); !strings.Contains(s, `command -v "herdr"`) {
		t.Fatalf("safe name missing: %s", s)
	}
}
