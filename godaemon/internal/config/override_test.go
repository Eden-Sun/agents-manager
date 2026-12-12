package config_test

import (
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestRejectNonTableRuntimeOverride(t *testing.T) {
	const good = "[agents]\nuser_time_zone='UTC'\n" + contractProject + contractBot + "runtime_override = { enabled = true }\n"
	for _, value := range []string{"42", "true", "[1, 2]", "'invalid'"} {
		for _, tc := range []struct{ scope, body, location string }{
			{"project", contractProject, "projects[0]"},
			{"bot", contractProject + contractBot, "bots[0]"},
		} {
			t.Run(tc.scope+"/"+value, func(t *testing.T) {
				ctx := t.Context()
				path := scratch(t, good)
				store, err := config.OpenLiveStore(ctx, path, localfs.New())
				if err != nil {
					t.Fatal(err)
				}
				reader, err := config.OpenReader(ctx, path, localfs.New())
				if err != nil {
					t.Fatal(err)
				}
				bad := "[agents]\nuser_time_zone='Asia/Taipei'\n" + tc.body + "runtime_override = " + value + "\n"
				externalWrite(t, path, bad)
				check := func(err error) {
					t.Helper()
					if err == nil || !strings.Contains(err.Error(), "projects[0]") || !strings.Contains(err.Error(), tc.location) || !strings.Contains(err.Error(), "runtime_override") {
						t.Errorf("missing override location: %v", err)
					}
				}
				_, err = config.Load(filepath.Dir(path))
				check(err)
				_, err = config.OpenShadowStore(ctx, path, localfs.New())
				check(err)
				_, err = config.OpenLiveStore(ctx, path, localfs.New())
				check(err)
				_, err = config.OpenReader(ctx, path, localfs.New())
				check(err)

				var warnings strings.Builder
				prev := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn})))
				t.Cleanup(func() { slog.SetDefault(prev) })
				fresh, err := store.Fresh(ctx)
				if err != nil || fresh.Agents.ToPort().TimeZone() != "UTC" || !strings.Contains(warnings.String(), "runtime_override") {
					t.Errorf("store reload: %v, %v, %s", fresh.Agents.ToPort().TimeZone(), err, warnings.String())
				}
				warnings.Reset()
				agents, err := reader.AgentsFresh(ctx)
				if err != nil || agents.TimeZone() != "UTC" || !strings.Contains(warnings.String(), "runtime_override") {
					t.Errorf("reader reload: %v, %v, %s", agents.TimeZone(), err, warnings.String())
				}
				if err := store.Update(ctx, setHerdr("edited")); err == nil {
					t.Error("accepted write over invalid override")
				}
				checkContractBytes(t, path, bad)
			})
		}
	}
}
