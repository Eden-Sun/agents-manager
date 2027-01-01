package main

import (
	"context"
	"errors"
	"testing"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAConditionalWorkModeSwitchOffIsOneStepWithItsCheck(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	const id = "work-mode-off-test"
	if err := c.hosts.project.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := config.NewProject(t.TempDir(), "project")
		p.ID = new(string)
		*p.ID = id
		p.WorkMode = true
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rt := c.api.runtime
	rt.Config = apiConfigWriter{c}
	on := func() bool {
		t.Helper()
		cfg, err := c.hosts.cfg.Get()
		if err != nil {
			t.Fatal(err)
		}
		return findProject(&cfg, id).WorkMode
	}
	notDue := errors.New("not due")
	if err := apicore.SetWorkModeIf(ctx, &rt, id, false, func(context.Context) error { return notDue }); !errors.Is(err, notDue) || !on() {
		t.Fatal("a refused precondition must write nothing", err, on())
	}
	enabled := make(chan error, 1)
	err := apicore.SetWorkModeIf(ctx, &rt, id, false, func(context.Context) error {
		go func() { enabled <- apicore.SetWorkMode(ctx, &rt, id, true) }()
		select {
		case err := <-enabled:
			t.Error("a user write slipped in between the check and the switch-off", err)
		case <-time.After(200 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-enabled; err != nil || !on() {
		t.Fatal("the later user write must win", err, on())
	}
}

func TestSwitchingOutOfExpertModeClearsWorkMode(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	const id = "work-mode-mode-test"
	expert, plain := "expert", "parent_child"
	if err := c.hosts.project.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := config.NewProject(t.TempDir(), "project")
		p.ID = new(string)
		*p.ID = id
		p.Mode = &expert
		p.WorkMode = true
		botID, role := "work-mode-mode-manager", "manager"
		p.Bots = []config.BotCfg{{ID: &botID, Name: "boss", Kind: "claude", Role: &role}}
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	row := func() (on int64, since *string) {
		t.Helper()
		if err := c.api.runtime.Store.Read(func(q db.CoreConn) error {
			p, err := db.ProjectByID(ctx, q, id)
			if err == nil {
				on, since = p.WorkMode, p.WorkModeSince
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return on, since
	}
	writer := apiConfigWriter{c}
	if err := writer.PatchProject(ctx, id, apicore.ProjectPatch{Mode: &expert}); err != nil {
		t.Fatal(err)
	}
	if on, since := row(); on != 1 || since == nil {
		t.Fatal("staying in expert mode must keep work mode", on, since)
	}
	if err := writer.PatchProject(ctx, id, apicore.ProjectPatch{Mode: &plain}); err != nil {
		t.Fatal(err)
	}
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	if on, since := row(); findProject(&cfg, id).WorkMode || on != 0 || since != nil {
		t.Fatal("work mode must be cleared", findProject(&cfg, id).WorkMode, on, since)
	}
}
