package agyinstall

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fakeAuth struct{}

func (fakeAuth) PortMode() ports.Mode { return ports.ModeReplay }
func (fakeAuth) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1, Ticket: 1}, nil
}
func (fakeAuth) IsCurrent(context.Context, ports.HostFence) (bool, error)    { return true, nil }
func (fakeAuth) ClaimPublish(context.Context, ports.HostFence) (bool, error) { return true, nil }
func (fakeAuth) Home(context.Context, ports.HostFence) (string, error)       { return "/home/x", nil }

type publishingDetector struct {
	cache   *tools.Cache
	version string
}

func (p publishingDetector) Detect(ctx context.Context, host string, fence ports.HostFence) (string, error) {
	v := p.version
	p.cache.Publish(ctx, fakeAuth{}, host, tools.HostTools{Tools: map[string]tools.ToolInfo{agyKind: {Installed: true, Version: &v}}}, fence)
	return "", nil
}

func TestAnInstallWithoutTheSuccessMarkerIsAFailureNotASuccess(t *testing.T) {
	svc, env, _, det := newInstallFixture(t, 100)
	env.installOut = "the script ended but printed nothing useful\n"
	_, err := svc.Install(context.Background(), installTestHost+"-nomark")
	ie := requireFailedInstall(t, err, "install_failed")
	if det.calls != 0 {
		t.Fatalf("no marker means no re-detection, got %d", det.calls)
	}
	if ie.Message == "" {
		t.Fatal("the failure must say why")
	}
}

func TestAnInstallThatRedetectsTheOldVersionFailsWithItsReason(t *testing.T) {
	svc, _, _, _ := newInstallFixture(t, 100)
	svc.d.Detector = publishingDetector{cache: svc.d.Tools, version: "1.2.0"}
	_, err := svc.Install(context.Background(), installTestHost+"-old")
	ie := requireFailedInstall(t, err, "not_on_path")
	if ie.Message == "" {
		t.Fatal("the failure must say why")
	}
}

func TestAHostThatIsOfflineIsRefusedWithItsReasonBeforeAnythingRuns(t *testing.T) {
	svc, env, _, _ := newInstallFixture(t, 100)
	svc.d.Connected = func(string) bool { return false }
	_, err := svc.Install(context.Background(), installTestHost+"-offline")
	requireFailedInstall(t, err, "host_disconnected")
	if len(env.scripts) != 0 {
		t.Fatalf("an offline host ran %d scripts", len(env.scripts))
	}
}

func TestOnlyAnExactVersionCountsAsTheWantedOne(t *testing.T) {
	cases := []struct {
		output, want string
		ok           bool
	}{
		{"1.3.0", "1.3.0", true},
		{"agy v1.3.0", "1.3.0", true},
		{"11.3.0", "1.3.0", false},
		{"1.3.01", "1.3.0", false},
		{"1.3", "1.3.0", false},
		{"", "1.3.0", false},
	}
	for _, c := range cases {
		if got := hasVersion(c.output, c.want); got != c.ok {
			t.Errorf("hasVersion(%q, %q) = %v, want %v", c.output, c.want, got, c.ok)
		}
	}
}

func TestEachPlatformPicksItsOwnOfficialPackage(t *testing.T) {
	probe := func(s, m string, musl int) string {
		flag := "0"
		if musl == 1 {
			flag = "1"
		}
		return "AM_UNAME " + s + " " + m + "\nAM_MUSL " + flag + "\n"
	}
	cases := []struct {
		probe string
		want  string
		ok    bool
	}{
		{probe("Darwin", "arm64", 0), "darwin_arm64", true},
		{probe("Darwin", "x86_64", 0), "darwin_amd64", true},
		{probe("Linux", "x86_64", 0), "linux_amd64", true},
		{probe("Linux", "x86_64", 1), "linux_amd64_musl", true},
		{probe("Linux", "aarch64", 0), "linux_arm64", true},
		{probe("Linux", "aarch64", 1), "linux_arm64_musl", true},
		{probe("Linux", "riscv64", 0), "", false},
		{probe("FreeBSD", "amd64", 0), "", false},
		{"nothing useful", "", false},
	}
	for _, c := range cases {
		got, ok := PlatformOf(c.probe)
		if ok != c.ok || got != c.want {
			t.Errorf("PlatformOf(%q) = %q,%v; want %q,%v", c.probe, got, ok, c.want, c.ok)
		}
	}
}
