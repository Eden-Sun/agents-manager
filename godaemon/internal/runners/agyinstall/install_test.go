package agyinstall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	installTestSHA  = "fdcad6863b07ab28ab523451b17b670f1c820af40ab2b1bfead68ed927900da03fbb905cf362faec715679fbc8775331508d203373258255101d85afda9a1cb6"
	installTestOK   = "AM_AGY_INSTALLED /Users/me/.local/bin/agy 1.3.0\n"
	installTestHost = "agy-install-host"
)

type fakeInstallEnv struct {
	probe      string
	manifest   string
	installOut string
	installErr error
	scripts    []string
}

func (f *fakeInstallEnv) Run(_ context.Context, _ ports.HostFence, script string, _ time.Duration) (string, error) {
	f.scripts = append(f.scripts, script)
	if script == PlatformProbeSh {
		return f.probe, nil
	}
	return f.installOut, f.installErr
}

func (f *fakeInstallEnv) Manifest(_ context.Context, _ string) (string, error) {
	return f.manifest, nil
}

type fakeInstallHosts struct {
	okChecks int
	checks   int
}

func (f *fakeInstallHosts) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1, Ticket: 1}, nil
}

func (f *fakeInstallHosts) IsCurrent(_ context.Context, _ ports.HostFence) (bool, error) {
	f.checks++
	return f.checks <= f.okChecks, nil
}

type fakeDetector struct{ calls int }

func (f *fakeDetector) Detect(_ context.Context, _ string, _ ports.HostFence) (string, error) {
	f.calls++
	return "", nil
}

func newInstallFixture(t *testing.T, okChecks int) (*Service, *fakeInstallEnv, *fakeInstallHosts, *fakeDetector) {
	t.Helper()
	env := &fakeInstallEnv{
		probe:      "AM_UNAME Linux x86_64\nAM_MUSL 0\n",
		manifest:   `{"version":"1.3.0","url":"` + scriptTestURL + `","sha512":"` + installTestSHA + `"}`,
		installOut: installTestOK,
	}
	hosts := &fakeInstallHosts{okChecks: okChecks}
	det := &fakeDetector{}
	svc, err := New(Deps{
		Env:       env,
		Hosts:     hosts,
		Connected: func(string) bool { return true },
		Tools:     tools.NewCache(),
		Detector:  det,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, env, hosts, det
}

func requireFailedInstall(t *testing.T, err error, reason string) *InstallError {
	t.Helper()
	var ie *InstallError
	if !errors.As(err, &ie) || ie.Kind != Failed {
		t.Fatalf("want a Failed install error, got %v", err)
	}
	if ie.Reason != reason {
		t.Fatalf("reason = %q, want %q（message：%s）", ie.Reason, reason, ie.Message)
	}
	return ie
}

func TestAHostThatIsAlreadyInstallingAgyRefusesASecondInstallWithoutRunningAnything(t *testing.T) {
	svc, env, _, det := newInstallFixture(t, 100)
	host := installTestHost + "-busy"
	release, ok := takeSlot(host)
	if !ok {
		t.Fatal("測試前名額就被佔住了")
	}
	defer release()

	_, err := svc.Install(context.Background(), host)
	var ie *InstallError
	if !errors.As(err, &ie) || ie.Kind != Busy {
		t.Fatalf("want Busy, got %v", err)
	}
	if _, err := svc.AgyInstall(context.Background(), host); !errors.Is(err, upstreamupdate.ErrInstallBusy) {
		t.Fatalf("AgyInstall 要回 ErrInstallBusy，got %v", err)
	}
	if len(env.scripts) != 0 || det.calls != 0 {
		t.Fatalf("忙碌時不該碰主機：scripts=%d detect=%d", len(env.scripts), det.calls)
	}
}

func TestAnAgyLockHeldByAnotherInstallIsBusyAndTheSlotIsReleased(t *testing.T) {
	svc, env, _, det := newInstallFixture(t, 100)
	host := installTestHost + "-locked"
	env.installErr = errors.New("exit status 75：" + cliupdate.LockedMark + " pid=123")

	_, err := svc.Install(context.Background(), host)
	var ie *InstallError
	if !errors.As(err, &ie) || ie.Kind != Busy {
		t.Fatalf("want Busy, got %v", err)
	}
	if det.calls != 0 {
		t.Fatalf("鎖住沒裝成，不能重新偵測：detect=%d", det.calls)
	}
	release, ok := takeSlot(host)
	if !ok {
		t.Fatal("結束後名額要放掉")
	}
	release()
}

func TestAFailedInstallNeverReportsSuccessAndNeverRedetectsTheHost(t *testing.T) {
	svc, env, _, det := newInstallFixture(t, 100)
	host := installTestHost + "-hash"
	env.installErr = errors.New("exit status 73：AM_AGY_SHA512_MISMATCH want=a got=b")

	_, err := svc.Install(context.Background(), host)
	ie := requireFailedInstall(t, err, "install_failed")
	if !strings.Contains(ie.Message, "AM_AGY_SHA512_MISMATCH") || !strings.Contains(ie.Message, host) {
		t.Fatalf("失敗原因要帶出腳本的錯誤與主機名：%s", ie.Message)
	}
	if det.calls != 0 {
		t.Fatalf("安裝沒成功就不能重新偵測：detect=%d", det.calls)
	}
}

func TestAHostThatChangedWhileReadingTheManifestIsSupersededAndNothingIsInstalled(t *testing.T) {
	svc, env, _, _ := newInstallFixture(t, 0)
	_, err := svc.Install(context.Background(), installTestHost+"-manifest")
	requireFailedInstall(t, err, "superseded")
	if len(env.scripts) != 1 {
		t.Fatalf("換代後只能有平台探測，不能跑安裝：scripts=%d", len(env.scripts))
	}
}

func TestAHostThatChangedDuringTheInstallIsSupersededAndNotRedetected(t *testing.T) {
	svc, _, _, det := newInstallFixture(t, 1)
	_, err := svc.Install(context.Background(), installTestHost+"-after")
	requireFailedInstall(t, err, "superseded")
	if det.calls != 0 {
		t.Fatalf("這次安裝作廢，不能重新偵測：detect=%d", det.calls)
	}
}

func TestAHostThatReconnectsWhileTheInstallRunsIsSupersededFromTheTransport(t *testing.T) {
	svc, _, _, det := newInstallFixture(t, 100)
	svcEnv := svc.d.Env.(*fakeInstallEnv)
	svcEnv.installErr = &ports.PortError{Kind: ports.PortConflict, Message: "fence stale"}
	_, err := svc.Install(context.Background(), installTestHost+"-reconnect")
	requireFailedInstall(t, err, "superseded")
	if det.calls != 0 {
		t.Fatalf("這次安裝作廢，不能重新偵測：detect=%d", det.calls)
	}
}
