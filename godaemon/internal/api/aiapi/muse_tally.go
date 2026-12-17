package aiapi

import (
	"context"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

var museTallyOnce sync.Once
var museTally *muse.UsageTally

func (rt *Runtime) museUsageTally() *muse.UsageTally {
	museTallyOnce.Do(func() {
		files := rt.Files
		statePath := ""
		if rt.DataDir != "" {
			statePath = path.Join(rt.DataDir, "muse-usage-tally.json")
		}
		museTally = muse.NewUsageTally(muse.TallyDeps{
			ListFiles: func(ctx context.Context) ([]string, error) {
				home, err := os.UserHomeDir()
				if err != nil {
					return nil, err
				}
				root := path.Join(muse.ClaudeAPIConfigDir(home), "projects")
				dirs, err := files.ReadDir(ctx, root)
				if err != nil {
					return nil, err
				}
				var out []string
				for _, d := range dirs {
					if !d.IsDir() {
						continue
					}
					entries, err := files.ReadDir(ctx, path.Join(root, d.Name()))
					if err != nil {
						continue
					}
					for _, e := range entries {
						if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
							out = append(out, path.Join(root, d.Name(), e.Name()))
						}
					}
				}
				return out, nil
			},
			Size: func(ctx context.Context, p string) (int64, error) {
				st, err := files.Stat(ctx, p)
				if err != nil {
					return 0, err
				}
				return st.Size(), nil
			},
			ReadSince: func(ctx context.Context, p string, offset int64, maxBytes int) ([]byte, error) {
				h, err := files.OpenRegular(ctx, p)
				if err != nil {
					return nil, err
				}
				defer h.Close()
				return h.ReadAt(ctx, offset, maxBytes)
			},
			Load: func() ([]byte, error) {
				if statePath == "" {
					return nil, nil
				}
				return files.ReadFile(context.Background(), statePath, 16*1024*1024)
			},
			Save: func(data []byte) error {
				if statePath == "" {
					return nil
				}
				return files.WriteFileAtomic(context.Background(), statePath, data, 0o600)
			},
		})
	})
	return museTally
}

func (rt *Runtime) museSpent(ctx context.Context, since time.Time) (spentMicrousd int64, usage muse.TokenUsage) {
	totals, err := rt.museUsageTally().Refresh(ctx, since)
	if err != nil {
		return 0, muse.TokenUsage{}
	}
	return totals.CostMicrousd(), totals
}
