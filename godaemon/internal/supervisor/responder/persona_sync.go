package responder

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const setPersonaSQL = `UPDATE supervisor_roles SET persona_text=?, persona_hash=?, persona_source='api', persona_updated_at=?,
                persona_version=persona_version+1, updated_at=? WHERE role='responder'`

type PersonaDeps struct {
	Store   *db.CoreStore
	FS      ports.LocalFS
	Config  ConfigUpdater
	DataDir string
}

func SetPersona(ctx context.Context, s *db.CoreStore, text string, expected *int64) (int64, error) {
	if s == nil {
		return 0, ErrUnwired
	}
	row, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil {
		return 0, upstream(err)
	}
	same := is(row.PersonaText, text)
	if expected != nil && *expected != row.PersonaVersion && !same {
		return 0, ports.NewLcConflict("the persona changed since you read it", map[string]any{
			"reason": "version_mismatch", "expected": *expected, "current": row.PersonaVersion,
		})
	}
	if same {
		return row.PersonaVersion, nil
	}
	now := db.Now()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, setPersonaSQL, text, persona.Hash(text), now, now)
		return err
	}); err != nil {
		return 0, upstream(err)
	}
	if row, err = store.GetRole(ctx, s, store.RoleResponder); err != nil {
		return 0, upstream(err)
	}
	return row.PersonaVersion, nil
}

func SetPersonaIn(cfg *config.Config, botID, text string) bool {
	found := false
	for i := range cfg.Projects {
		for j := range cfg.Projects[i].Bots {
			if bot := &cfg.Projects[i].Bots[j]; is(bot.ID, botID) {
				bot.Persona = str(text)
				found = true
				break
			}
		}
	}
	return found
}

func ApplyPersona(ctx context.Context, d PersonaDeps, text string) error {
	if unwired(d.Store, d.FS, d.Config) || d.DataDir == "" {
		return ErrUnwired
	}
	row, err := store.GetRole(ctx, d.Store, store.RoleResponder)
	if err != nil {
		return upstream(err)
	}
	if row.BotID == nil {
		return nil
	}
	botID := *row.BotID
	if err := d.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		if !SetPersonaIn(cfg, botID, text) {
			return errors.New("responder bot is missing from config")
		}
		return nil
	}); err != nil {
		return upstream(err)
	}
	if err := writeAtomic(ctx, d.FS, filepath.Join(Dir(d.DataDir), "persona.md"), []byte(text)); err != nil {
		return upstream(err)
	}
	return nil
}
