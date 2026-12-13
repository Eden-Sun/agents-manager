package start

import (
	"context"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func KindVerdict(host, kind string, found *string) error {
	if found == nil {
		return nil
	}
	path := *found
	if path != "" && filepath.IsAbs(path) {
		slog.Debug("kind preflight ok", "host", host, "kind", kind, "path", path)
		return nil
	}
	where := "主機 " + host
	if host == localHost {
		where = "本機"
	}
	if kind == "agy" {
		return errors.New(where + "尚未安裝 agy。請在額度欄的 agy 格（或新增 bot 的 kind 選單）按「安裝 agy」，由 AG Man 從官方下載並驗 sha512 後裝到 ~/.local/bin/agy（不跑官方 install.sh）；裝好、登入後再啟動這顆 bot。")
	}
	return fmt.Errorf("%s上找不到 `%s` 執行檔（用登入 shell 檢查 `command -v %s` 沒有結果）。請先在該主機安裝 %s，或確認它在登入 shell 的 PATH 中；遠端主機也可在主機設定的 remote_path 補上路徑。", where, kind, kind, kind)
}

func EnsureKindInstalled(ctx context.Context, probe ports.KindProbe, host, kind string) error {
	kind = kinds.Harness(kind)
	if !slices.Contains(tools.Kinds, kind) {
		return fmt.Errorf("未知的 bot kind `%s`", kind)
	}
	found, err := probe.ProbeKind(ctx, ports.HostID(host), kind)
	if err != nil {
		slog.Warn("kind preflight could not run; continuing", "host", host, "kind", kind, "error", err)
		return nil
	}
	return KindVerdict(host, kind, found)
}
