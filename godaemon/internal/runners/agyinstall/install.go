package agyinstall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	installTimeout = 300 * time.Second
	probeTimeout   = 20 * time.Second
	agyKind        = "agy"
)

var ErrMissingDeps = errors.New("agy install: every dependency is required")

type ErrorKind int

const (
	UnknownHost ErrorKind = iota + 1
	Busy
	Failed
)

type InstallError struct {
	Kind    ErrorKind
	Reason  string
	Message string
}

func (e *InstallError) Error() string {
	switch e.Kind {
	case UnknownHost:
		return "UnknownHost"
	case Busy:
		return "Busy(" + strconv.Quote(e.Message) + ")"
	case Failed:
	}
	return "Failed { reason: " + strconv.Quote(e.Reason) + ", message: " + strconv.Quote(e.Message) + " }"
}

func failed(reason, message string) *InstallError {
	return &InstallError{Kind: Failed, Reason: reason, Message: message}
}

type Installed struct {
	Host          string
	Platform      string
	From          *string
	To            string
	Path          *string
	AlreadyLatest bool
}

func (i Installed) JSON() map[string]any {
	return map[string]any{"host": i.Host, "platform": i.Platform, "from": i.From, "to": i.To, "path": i.Path, "already_latest": i.AlreadyLatest}
}

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
}

type Detector interface {
	Detect(ctx context.Context, host string, fence ports.HostFence) (string, error)
}

type Deps struct {
	Env          Env
	Hosts        Hosts
	Connected    func(host string) bool
	Tools        *tools.Cache
	Detector     Detector
	KindDisabled func(ctx context.Context, host, kind string) bool
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Env == nil || d.Hosts == nil || d.Connected == nil || d.Tools == nil || d.Detector == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d}, nil
}

var running = struct {
	sync.Mutex
	hosts map[string]bool
}{hosts: map[string]bool{}}

func takeSlot(host string) (release func(), ok bool) {
	running.Lock()
	defer running.Unlock()
	if running.hosts[host] {
		return nil, false
	}
	running.hosts[host] = true
	return func() {
		running.Lock()
		defer running.Unlock()
		delete(running.hosts, host)
	}, true
}

func hasVersion(output, want string) bool {
	for _, t := range strings.Fields(output) {
		if strings.TrimLeft(t, "v") == want {
			return true
		}
	}
	return false
}

func (s *Service) cached(host string) tools.ToolInfo {
	ht, _ := s.d.Tools.Snapshot(host)
	return ht.Tools[agyKind]
}

func (s *Service) current(ctx context.Context, fence ports.HostFence) bool {
	ok, err := s.d.Hosts.IsCurrent(ctx, fence)
	return err == nil && ok
}

func staleFence(err error) bool {
	return errors.Is(err, &ports.PortError{Kind: ports.PortConflict})
}

func (s *Service) Latest(ctx context.Context) (string, error) { return LatestVersion(ctx, s.d.Env) }

func (s *Service) AgyInstall(ctx context.Context, host string) (string, error) {
	done, err := s.Install(ctx, host)
	var ie *InstallError
	if errors.As(err, &ie) && ie.Kind == Busy {
		return "", upstreamupdate.ErrInstallBusy
	}
	return done.To, err
}

func (s *Service) Install(ctx context.Context, host string) (Installed, error) {
	if s.d.KindDisabled != nil && s.d.KindDisabled(ctx, host, "agy") {
		return Installed{}, failed("kind_disabled", "主機 "+host+" 的 agy 已停用（kind_prefs），略過安裝")
	}
	fencePtr, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return Installed{}, err
	}
	if fencePtr == nil {
		return Installed{}, &InstallError{Kind: UnknownHost}
	}
	fence := *fencePtr
	release, ok := takeSlot(host)
	if !ok {
		return Installed{}, &InstallError{Kind: Busy, Message: host + " 已經在安裝 agy，這一下沒有再開一次"}
	}
	defer release()
	if host != hosts.LocalHost && !s.d.Connected(host) {
		return Installed{}, failed("host_disconnected", host+" 現在連不上，沒有安裝")
	}
	gone := func(phase string) error {
		return failed("superseded", fmt.Sprintf("%s 在%s時重連或改指到另一台，這次安裝作廢", host, phase))
	}

	probe, err := s.d.Env.Run(ctx, fence, PlatformProbeSh, probeTimeout)
	if staleFence(err) {
		return Installed{}, gone("讀官方版本")
	}
	if err != nil {
		return Installed{}, failed("probe_failed", fmt.Sprintf("讀不到 %s 的作業系統：%s", host, err))
	}
	platform, ok := PlatformOf(probe)
	if !ok {
		return Installed{}, failed("unsupported_platform",
			fmt.Sprintf("%s 的平台 agy 沒有官方安裝包（%s）", host, strings.ReplaceAll(strings.TrimSpace(probe), "\n", " ")))
	}
	raw, err := s.d.Env.Manifest(ctx, platform)
	if err != nil {
		return Installed{}, failed("manifest_unavailable", err.Error())
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		return Installed{}, failed("manifest_invalid", err.Error())
	}
	if !s.current(ctx, fence) {
		return Installed{}, gone("讀官方版本")
	}

	before := s.cached(host)
	var from *string
	if before.Installed {
		from = before.Version
	}
	if from != nil && hasVersion(*from, manifest.Version) {
		return Installed{Host: host, Platform: platform, From: from, To: manifest.Version, Path: before.Path, AlreadyLatest: true}, nil
	}

	slog.Info("installing agy from the official manifest", "host", host, "platform", platform, "version", manifest.Version)
	out, err := s.d.Env.Run(ctx, fence, cliupdate.LockedScript(InstallLock, InstallBody(manifest)), installTimeout)
	switch {
	case staleFence(err):
		return Installed{}, gone("安裝")
	case err != nil && strings.Contains(err.Error(), cliupdate.LockedMark):
		return Installed{}, &InstallError{Kind: Busy, Message: host + " 已經有另一個 agy 安裝在跑（上一次沒結束、或別的實例開的），這次沒有再裝一次"}
	case err != nil:
		return Installed{}, failed("install_failed", fmt.Sprintf("在 %s 安裝 agy 失敗：%s", host, err))
	}
	if !s.current(ctx, fence) {
		return Installed{}, gone("安裝")
	}
	path, version, ok := installedMarker(out)
	if !ok {
		return Installed{}, failed("install_failed", "安裝腳本跑完了但沒有成功標記："+cliupdate.Tail(out))
	}

	if err := s.detect(ctx, host); err != nil {
		return Installed{}, failed("verify_failed", fmt.Sprintf("agy 已寫入 %s，但重新偵測 %s 失敗：%s", path, host, err))
	}
	seen := s.cached(host)
	if !seen.Installed || seen.Version == nil || !hasVersion(*seen.Version, manifest.Version) {
		return Installed{}, failed("not_on_path",
			fmt.Sprintf("agy %s 已寫入 %s 的 %s，但那台重新偵測沒看到它（多半是 ~/.local/bin 不在 PATH）；請把它加進那台的登入 shell PATH", version, host, path))
	}
	if seen.Path != nil {
		path = *seen.Path
	}
	return Installed{Host: host, Platform: platform, From: from, To: manifest.Version, Path: &path}, nil
}

func (s *Service) detect(ctx context.Context, host string) error {
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("unknown host `%s`", host)
	}
	_, err = s.d.Detector.Detect(ctx, host, *fence)
	return err
}
