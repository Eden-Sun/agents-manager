package preflight

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestAKeyThatReadsBackAsOnlyWhitespaceIsRefused(t *testing.T) {
	r := newRig(t)
	bot, project := enabledClaude(r, t)
	ctx := context.Background()
	for _, body := range []string{"  \n", "", "\t\r\n "} {
		pre, err := New(Deps{
			Config:  func(context.Context) (config.Config, error) { return r.cfg, nil },
			ReadKey: func(context.Context, string) (string, error) { return body, nil },
			Files:   localfs.New(),
			Hosts:   r.hosts,
			Sandbox: r.sandbox,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != reasonKeyUnavailable {
			t.Errorf("%q: reason = %q", body, got)
		}
	}
	pre, _ := New(Deps{
		Config:  func(context.Context) (config.Config, error) { return r.cfg, nil },
		ReadKey: func(context.Context, string) (string, error) { return " " + testKey + "\n", nil },
		Files:   localfs.New(),
		Hosts:   r.hosts,
		Sandbox: r.sandbox,
	})
	if got := pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "" {
		t.Fatalf("a real key with surrounding whitespace is usable: %q", got)
	}
}

func TestNewRefusesEachMissingDependencyWithoutPanicking(t *testing.T) {
	full := func() Deps {
		return Deps{
			Config:  func(context.Context) (config.Config, error) { return config.DefaultConfig(), nil },
			ReadKey: func(context.Context, string) (string, error) { return "", nil },
			Files:   localfs.New(),
			Hosts:   fakeHosts{},
			Sandbox: &fakeSandbox{},
		}
	}
	if _, err := New(full()); err != nil {
		t.Fatal(err)
	}
	for name, drop := range map[string]func(*Deps){
		"Config":  func(d *Deps) { d.Config = nil },
		"ReadKey": func(d *Deps) { d.ReadKey = nil },
		"Files":   func(d *Deps) { d.Files = nil },
		"Hosts":   func(d *Deps) { d.Hosts = nil },
		"Sandbox": func(d *Deps) { d.Sandbox = nil },
	} {
		d := full()
		drop(&d)
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s: panicked: %v", name, p)
				}
			}()
			pre, err := New(d)
			if !errors.Is(err, ErrNotReady) || pre != nil {
				t.Errorf("%s: pre=%v err=%v", name, pre, err)
			}
		}()
	}
}
