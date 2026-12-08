package tools

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LocalHost          = "local"
	SourceConfig       = "config"
	SourceShell        = "shell"
	AgyDefaultIdentity = "ag0"
	claudeKind         = "claude"
	codexKind          = "codex"
	grokKind           = "grok"
	agyKind            = "agy"
)

var Kinds = []string{"claude", "codex", "grok", "agy"}

var ShellIdentityNames = []string{"cc0", "cc1", "cc2", "cc3", "cc4", "cc5", "cc6"}

const (
	ProbeTimeout         = 40 * time.Second
	IdentityProbeTimeout = 90 * time.Second
	AgyShadowTimeout     = 20 * time.Second
)

type ToolInfo struct {
	Installed bool    `json:"installed"`
	Path      *string `json:"path"`
	Version   *string `json:"version"`
	LoggedIn  *bool   `json:"logged_in"`
}

type IdentityInfo struct {
	Name           string  `json:"name"`
	Kind           string  `json:"kind"`
	LoggedIn       *bool   `json:"logged_in"`
	Reason         *string `json:"reason"`
	CheckedAt      *string `json:"checked_at,omitempty"`
	Basis          *string `json:"basis,omitempty"`
	Account        *string `json:"account,omitempty"`
	Plan           *string `json:"plan,omitempty"`
	LoginExpiresAt *int64  `json:"login_expires_at,omitempty"`
	Source         string  `json:"source"`
	ConfigDir      *string `json:"config_dir,omitempty"`
}

func UnknownIdentity(name, kind, source string, configDir *string) IdentityInfo {
	return IdentityInfo{Name: name, Kind: kind, Source: source, ConfigDir: configDir}
}

type HostTools struct {
	Tools           map[string]ToolInfo     `json:"tools"`
	Identities      map[string]IdentityInfo `json:"identities"`
	ShellIdentities []Identity              `json:"shell_identities"`
	UTCOffsetSecs   *int                    `json:"utc_offset_secs"`
	HerdrCLI        *string                 `json:"herdr_cli"`
	CheckedAt       string                  `json:"checked_at"`
}

type Identity struct {
	Name string
	Kind string
	Host string
	Env  map[string]string
	Args []string
}

func (i Identity) Hostless() bool {
	return trimSpace(i.Host) == ""
}

func (i Identity) HostOrLocal() string {
	if h := trimSpace(i.Host); h != "" {
		return h
	}
	return LocalHost
}

type Authority interface {
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
	ClaimPublish(fence ports.HostFence) bool
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Deps struct {
	Exec   ports.HostExecPort
	Auth   Authority
	Config func(ctx context.Context) []Identity
	Cache  *Cache
	Now    func() string
}

var ErrSuperseded = errors.New("host reconnected or reconfigured during detection; stale result discarded")

type SupersededError struct {
	Host string
}

func (e SupersededError) Error() string {
	return fmt.Sprintf("host `%s` was reconnected/reconfigured during detection; stale result discarded", e.Host)
}

func (e SupersededError) Unwrap() error {
	return ErrSuperseded
}
