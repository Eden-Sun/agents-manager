package main

import (
	"context"
	"errors"
	"testing"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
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
