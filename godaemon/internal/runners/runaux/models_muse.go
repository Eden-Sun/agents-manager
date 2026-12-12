package runaux

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const museCLITimeout = 30 * time.Second

func (m *Models) MuseCLI(ctx context.Context, host string, configHome *string, args string) (string, error) {
	exe, ok := m.Tools.CachedPath(ctx, host, muse.Kind)
	if !ok {
		exe = muse.Kind
	}
	return m.museSh(ctx, host, muse.CLIScript(exe, configHome, args))
}

func (m *Models) museSh(ctx context.Context, host, script string) (string, error) {
	if host != localHost {
		return m.execOK(ctx, host, script, museCLITimeout)
	}
	res, err := m.execRaw(ctx, host, script, museCLITimeout)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return "", errors.New("`muse` timed out")
		}
		return "", err
	}
	return res.Stdout, nil
}

func museAPIKeyReady(keyFile string) bool {
	if strings.TrimSpace(keyFile) == "" {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(config.ExpandHome(keyFile, home))
	return err == nil
}

func withAPIModel(list []Model) []Model {
	for i, row := range list {
		if id, _ := row["id"].(string); id == muse.APIModelRealID {
			alias := maps.Clone(row)
			alias["id"] = muse.APIModelID
			alias["display_name"] = muse.APIDisplayName
			alias["is_default"] = false
			out := make([]Model, 0, len(list)+1)
			out = append(out, list[:i+1]...)
			out = append(out, alias)
			out = append(out, list[i+1:]...)
			return out
		}
	}
	return list
}

func (m *Models) museModelList(ctx context.Context, host string, identity *string) ([]Model, error) {
	home, err := m.identityHome(ctx, host, identity, muse.Kind, muse.ConfigHomeVar)
	if err != nil {
		return nil, err
	}
	text, err := m.MuseCLI(ctx, host, home, "exec --list-models")
	if err != nil {
		return nil, err
	}
	catalog, err := m.museSh(ctx, host, muse.CatalogScript())
	if err != nil {
		catalog = ""
	}
	settings, err := m.museSh(ctx, host, muse.SettingsScript(home))
	if err != nil {
		settings = ""
	}
	list := muse.Models(text, catalog, settings)
	if host == localHost && m.MuseAPI != nil {
		cfg := m.MuseAPI(ctx)
		if cfg.Enabled && museAPIKeyReady(cfg.KeyFile) {
			list = withAPIModel(list)
		}
	}
	if len(list) == 0 {
		if muse.NotLoggedIn(text) {
			return nil, fmt.Errorf("muse is not logged in on host `%s`", host)
		}
		return nil, fmt.Errorf("could not parse `muse exec --list-models` output:\n%s", strings.TrimSpace(text))
	}
	return list, nil
}
