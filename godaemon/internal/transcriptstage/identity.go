package transcriptstage

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const Missing = "transcript_missing"

type Stager struct {
	Allow func(dest string) error
}

func canonical(path string) (string, bool) {
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		real, err = filepath.Abs(real)
	}
	return real, err == nil
}

func (s Stager) allowed(dest string) error {
	if s.Allow == nil {
		return errors.New("transcript staging has no write gate wired")
	}
	return s.Allow(dest)
}

func (s Stager) SwitchIdentity(botName, src, newProjects string) string {
	if transcriptread.Preserved(src) {
		return Missing
	}
	if _, err := os.Stat(src); err != nil {
		return Missing
	}
	name, cwdDir := filepath.Base(src), filepath.Dir(src)
	oldProjects := filepath.Dir(cwdDir)
	was, okWas := canonical(oldProjects)
	now, okNow := canonical(newProjects)
	if (okWas && okNow && was == now) || (!(okWas && okNow) && filepath.Clean(oldProjects) == filepath.Clean(newProjects)) {
		return ""
	}
	if !IsClaudeTranscript(src) {
		slog.Warn("identity switch：來源不是 projects/<cwd>/<id>.jsonl 的一般檔，不複製，改開新對話", "bot", botName, "from", src)
		return Missing
	}
	destDir := filepath.Join(newProjects, filepath.Base(cwdDir))
	if err := s.allowed(destDir); err != nil {
		slog.Warn("identity switch：不允許寫入新身份的 projects 目錄，改開新對話", "bot", botName, "to", destDir, "error", err)
		return Missing
	}
	staged, err := StageFile(src, destDir, name)
	if err != nil {
		slog.Warn("identity switch：複製 session 檔到新身份失敗，改開新對話", "bot", botName, "from", src, "to", destDir, "error", err)
		return Missing
	}
	switch staged.Outcome {
	case KeptLongerDestination:
		slog.Info("identity switch：新身份那邊的 session 檔已經比來源長，沿用它不覆蓋", "bot", botName, "dest", filepath.Join(destDir, name))
	case Diverged:
		slog.Warn("identity switch：新身份那邊的 session 檔跟來源分岔，舊的改名留在旁邊", "bot", botName, "set_aside", staged.SetAside)
	case Copied, Unchanged:
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	companion := filepath.Join(cwdDir, stem)
	if st, err := os.Stat(companion); err == nil && st.IsDir() {
		if err := CopyDirPrivate(companion, filepath.Join(destDir, stem)); err != nil {
			slog.Warn("identity switch：session 附屬目錄複製失敗（不影響主對話檔）", "bot", botName, "error", err)
		}
	}
	slog.Info("identity switch：session 檔已搬到新身份的 projects 目錄，可以接回對話", "bot", botName, "from", src, "to", filepath.Join(destDir, name))
	return ""
}
