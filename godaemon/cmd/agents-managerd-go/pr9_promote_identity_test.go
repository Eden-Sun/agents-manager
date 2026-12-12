//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestPR9PromoteRefusesMissingIdentityBeforeWriting(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	path := c.hosts.cfg.Path()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	identity := "pr9-missing-identity"
	bot := reconcile.PromotedBot{Child: db.Bot{Identity: &identity}, ProjectID: "pr1proj", NewID: "pr9new", Name: "promoted"}
	err = (&reconcileWorld{c: c}).CreatePromotedBot(wireCtx, bot)
	if err == nil || err.Error() != "references unknown identity `pr9-missing-identity`" {
		t.Errorf("create error=%v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("config changed: %v", err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id=? OR name=?", bot.NewID, bot.Name); n != 0 {
		t.Fatalf("promoted rows=%d", n)
	}
}

func TestPR9PromoteRefusesIdentityDeletedAfterLookup(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	identity := "pr9-identity"
	if err := c.hosts.cfg.Update(wireCtx, func(cfg *config.Config) error {
		if len(cfg.Identities) != 1 {
			return errors.New("fixture needs exactly one configured identity")
		}
		cfg.Identities[0].Name = identity
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := c.hosts.cfg.Path()
	lookup := c.hosts.identities.Config
	snapshot := make(chan []tools.Identity, 1)
	deleted := make(chan struct{})
	c.hosts.identities.Config = func() ([]tools.Identity, error) {
		ids, err := lookup()
		snapshot <- ids
		<-deleted
		return ids, err
	}
	bot := reconcile.PromotedBot{Child: db.Bot{Identity: &identity}, ProjectID: "pr1proj", NewID: "pr9new", Name: "promoted"}
	created := make(chan error, 1)
	go func() { created <- (&reconcileWorld{c: c}).CreatePromotedBot(wireCtx, bot) }()
	var ids []tools.Identity
	select {
	case ids = <-snapshot:
	case err := <-created:
		t.Fatalf("create finished before taking the identity snapshot: %v", err)
	}
	removeErr := c.hosts.project.UpdateAndProject(wireCtx, func(cfg *config.Config) error {
		cfg.Identities = slices.DeleteFunc(cfg.Identities, func(id config.IdentityCfg) bool { return id.Name == identity })
		return nil
	})
	before, readErr := os.ReadFile(path)
	close(deleted)
	err := <-created
	if !slices.ContainsFunc(ids, func(id tools.Identity) bool { return id.Name == identity }) {
		t.Fatalf("snapshot did not include %q: %+v", identity, ids)
	}
	if removeErr != nil || readErr != nil || bytes.Contains(before, []byte(identity)) {
		t.Fatalf("identity removal did not reach disk: delete=%v read=%v", removeErr, readErr)
	}
	const want = "bot `promoted` references unknown identity `pr9-identity`"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("create error=%v, want %q", err, want)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Errorf("config changed after deletion: %v", err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id=? OR name=?", bot.NewID, bot.Name); n != 0 {
		t.Fatalf("promoted rows=%d", n)
	}
}
