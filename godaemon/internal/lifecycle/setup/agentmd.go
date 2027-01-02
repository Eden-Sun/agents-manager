package setup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
)

const (
	ChildFile      = "instructions.md"
	GrokRulesFile  = "grok-rules.md"
	PersonaFile    = "persona.md"
	agyPersonaMode = fs.FileMode(0o600)
	shimMode       = fs.FileMode(0o755)
	remoteEOF      = "AM_AGENT_MD_EOF"
)

const timeZoneSectionFormat = "## 使用者時區\n使用者時區：%s（目前 UTC%s）。跟使用者對話時，時間一律換算成這個時區並標 `(%s)`，例如 `10:28 (%s)`；跨日寫日期。log、DB、API 的 UTC 時間轉述前先換算。"

const sourceHeaderFormat = "[AG Man 指示來源：主機 %s；檔案 %s；SHA256 %s。此為啟動快照，檔案／主幹更新不代表這次 session 已重新載入。]\n\n%s"

type AgentMD struct {
	Configured bool
	Text       string
	Problems   []string
	Unreadable []string
}

func (a AgentMD) CLIDocsDisabled() bool { return a.Configured && len(a.Unreadable) == 0 }

func isRustSpace(r rune) bool { return unicode.IsSpace(r) }

func utcOffsetLabel(name string, now time.Time) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || name == "Local" {
		return "", false
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return "", false
	}
	_, secs := now.In(loc).Zone()
	sign := "+"
	if secs < 0 {
		sign, secs = "-", -secs
	}
	h, m := secs/3600, (secs%3600)/60
	if m == 0 {
		return sign + strconv.Itoa(h), true
	}
	return fmt.Sprintf("%s%d:%02d", sign, h, m), true
}

func timeZoneSection(tz string, now time.Time) string {
	offset, ok := utcOffsetLabel(tz, now)
	if ok {
		tz = strings.TrimSpace(tz)
	} else {
		tz = ports.DefaultUserTimeZone
		offset, ok = utcOffsetLabel(tz, now)
		if !ok {
			offset = "+8"
		}
	}
	return fmt.Sprintf(timeZoneSectionFormat, tz, offset, offset, offset)
}

type mdRead struct {
	text string
	err  error
}

func sourceDocument(path, host, text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf(sourceHeaderFormat, host, path, hex.EncodeToString(sum[:]), text)
}

func (d Deps) readLocalMD(ctx context.Context, file string) mdRead {
	home, err := d.localHome(ctx)
	if err != nil {
		home = ""
	}
	path := config.ExpandHome(file, home)
	data, err := d.FS.ReadFile(ctx, path, 0)
	if err != nil {
		return mdRead{err: errors.New(path + " 讀不到：" + rustio.Format(err))}
	}
	if !utf8.Valid(data) {
		return mdRead{err: errors.New(path + " 讀不到：stream did not contain valid UTF-8")}
	}
	return mdRead{text: string(data)}
}

func (d Deps) readRemoteMD(ctx context.Context, h Host, file string) mdRead {
	home, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return mdRead{err: errors.New(file + "（" + h.Name + "）：" + err.Error())}
	}
	path := config.ExpandHome(file, home)
	script := "F=" + hosts.SHQuote(path) + "\nif [ -r \"$F\" ]; then printf 'AM_MD_OK\\n'; cat \"$F\"; else printf 'AM_MD_MISSING\\n'; fi\n"
	out, err := d.sshExec(ctx, h, script)
	if err != nil {
		return mdRead{err: errors.New(path + "（" + h.Name + "）讀不到：" + err.Error())}
	}
	if head, body, found := strings.Cut(out, "\n"); found && head == "AM_MD_OK" {
		return mdRead{text: strings.ToValidUTF8(body, "�")}
	}
	return mdRead{err: errors.New(path + "（" + h.Name + "）讀不到")}
}

func collect(reads []mdRead) AgentMD {
	out := AgentMD{Configured: len(reads) > 0}
	var parts []string
	for _, r := range reads {
		switch {
		case r.err != nil:
			out.Unreadable = append(out.Unreadable, r.err.Error())
			out.Problems = append(out.Problems, r.err.Error())
		case strings.TrimSpace(r.text) != "":
			parts = append(parts, strings.TrimSpace(r.text))
		default:
			out.Problems = append(out.Problems, "有一份 agent md 是空檔")
		}
	}
	out.Text = strings.Join(parts, "\n\n")
	return out
}

func (d Deps) LoadAgentMD(ctx context.Context, project db.Project, skipAgentsMDIn *string) (AgentMD, error) {
	if d.Config == nil {
		return AgentMD{}, ports.NewPortError(ports.PortUnavailable, "ConfigReader 還沒接線")
	}
	agents, err := d.Config.AgentsFresh(ctx)
	if err != nil {
		return AgentMD{}, err
	}
	out := d.loadDocuments(ctx, project, agents, skipAgentsMDIn)
	section := timeZoneSection(agents.TimeZone(), d.Clock.Now())
	if body := strings.TrimSpace(out.Text); body != "" {
		out.Text = section + "\n\n" + body
	} else {
		out.Text = section
	}
	return out, nil
}

func (d Deps) loadDocuments(ctx context.Context, project db.Project, agents ports.AgentsConfig, skipAgentsMDIn *string) AgentMD {
	var reads []mdRead
	annotate := func(file, host string, r mdRead) {
		if r.err == nil {
			r.text = sourceDocument(file, host, r.text)
		}
		reads = append(reads, r)
	}
	if f, ok := agents.GlobalFile(); ok {
		annotate(f, localHost, d.readLocalMD(ctx, f))
	}
	var remote Host
	var known bool
	if project.Host != localHost {
		remote, known = d.Hosts.Lookup(ctx, project.Host)
	}
	skipped := ""
	if skipAgentsMDIn != nil {
		skipped = strings.TrimRight(*skipAgentsMDIn, "/") + "/AGENTS.md"
	}
	for _, f := range agents.ProjectFiles(project.ID, project.Label) {
		if skipped != "" && strings.TrimRight(f, "/") == skipped {
			continue
		}
		switch {
		case project.Host == localHost:
			annotate(f, localHost, d.readLocalMD(ctx, f))
		case known:
			annotate(f, project.Host, d.readRemoteMD(ctx, remote, f))
		default:
			reads = append(reads, mdRead{err: errors.New(f + "：未知主機 `" + project.Host + "`")})
		}
	}
	return collect(reads)
}

func (d Deps) PushUnreadableAlert(ctx context.Context, bot db.Bot, unreadable []string) {
	detail := strings.Join(unreadable, "；")
	key := "ops_alert:daemon:agent_md_unreadable:" + bot.ID + ":" + baseline.ShortHash([]byte(detail)) + ":" + d.Clock.Now().UTC().Format("2006010215")
	payload := map[string]any{
		"source":   "daemon",
		"reason":   "agent_md_unreadable",
		"subject":  bot.Name,
		"bot_id":   bot.ID,
		"bot_name": bot.Name,
		"detail":   "bot `" + bot.Name + "`（" + bot.ID + "）啟動時有 agent md 讀不到：" + detail,
		"action":   unreadableAction,
	}
	inserted, err := d.Inbox.PushOpsAlert(ctx, key, bot.ID, payload)
	if err != nil {
		logger.Warn("could not queue the agent md ops_alert", "bot", bot.Name, "error", err)
		return
	}
	if !inserted {
		return
	}
	body := `{"ops_alert":` + jsonString(key) + `}`
	if _, err := d.Events.Emit(ctx, ports.EventEnvelope{Kind: "supervisor_changed", PayloadJSON: body}); err != nil {
		logger.Warn("could not emit supervisor_changed", "bot", bot.Name, "error", err)
	}
}

const unreadableAction = "到設定的指示檔所在主機確認檔案存在、ssh／網路通（遠端專案的檔在專案那台主機上讀）。這次啟動 daemon 沒有關掉 CLI 自己的 CLAUDE.md／AGENTS.md，bot 仍讀得到 repo 的規則，但沒有帶到 [agents] 設定的那份；修好後重啟 bot 才會帶上。"

func PersonaPath(shimDir *string) (string, bool) {
	if shimDir == nil || *shimDir == "" || *shimDir == "/" {
		return "", false
	}
	return filepath.Dir(strings.TrimRight(*shimDir, "/")) + "/" + PersonaFile, true
}

func (d Deps) InstallChildInstructions(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool) {
	return d.installNamed(ctx, bot, project, shimDir, ChildFile, text, 0)
}

func (d Deps) InstallGrokRules(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool) {
	return d.installNamed(ctx, bot, project, shimDir, GrokRulesFile, text, 0)
}

func (d Deps) InstallPersona(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool) {
	return d.installNamed(ctx, bot, project, shimDir, PersonaFile, text, 0)
}

func (d Deps) InstallAgyPersona(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool) {
	return d.installNamed(ctx, bot, project, shimDir, PersonaFile, text, agyPersonaMode)
}

func (d Deps) installNamed(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, filename, text string, mode fs.FileMode) (string, bool) {
	sibling, ok := PersonaPath(shimDir)
	if !ok {
		return "", false
	}
	path := strings.TrimSuffix(sibling, PersonaFile) + filename
	var err error
	if project.Host == localHost {
		if err = d.writeIfChanged(ctx, path, text, shimMode); err == nil && mode != 0 {
			err = d.FS.Chmod(ctx, path, mode)
		}
	} else {
		var h Host
		if h, err = d.lookup(ctx, project.Host); err == nil {
			err = d.installRemoteFile(ctx, h, path, text, mode)
		}
	}
	if err != nil {
		logger.Warn("could not write the child instructions file", "bot", bot.Name, "host", project.Host, "error", err)
		return "", false
	}
	return path, true
}

func (d Deps) writeIfChanged(ctx context.Context, path, content string, mode fs.FileMode) error {
	if data, err := d.FS.ReadFile(ctx, path, 0); err == nil && string(data) == content {
		info, err := d.FS.Stat(ctx, path)
		if err != nil {
			return err
		}
		if info.Mode().Perm() != mode {
			return d.FS.Chmod(ctx, path, mode)
		}
		return nil
	}
	if err := d.FS.MkdirAll(ctx, filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return d.FS.WriteFileAtomic(ctx, path, []byte(content), mode)
}

func (d Deps) installRemoteFile(ctx context.Context, h Host, path, text string, mode fs.FileMode) error {
	for _, l := range rustLines(text) {
		if l == remoteEOF {
			return errors.New("instructions contain the heredoc terminator `" + remoteEOF + "`")
		}
	}
	out, err := d.sshExec(ctx, h, remoteInstructionsScript(path, text, mode))
	if err != nil {
		return err
	}
	if !strings.Contains(out, "AM_AGENT_MD_OK") {
		return errors.New("remote instructions install did not confirm:\n" + strings.TrimSpace(out))
	}
	return nil
}

func remoteInstructionsScript(path, text string, mode fs.FileMode) string {
	umask, chmod := "", ""
	if mode != 0 {
		umask = "umask 077\n"
		chmod = "chmod " + hosts.SHQuote(strconv.FormatUint(uint64(mode), 8)) + " \"$F\"\n"
	}
	return "set -e\n" + umask + "F=" + hosts.SHQuote(path) + "\nmkdir -p \"$(dirname \"$F\")\"\ncat > \"$F.new\" <<'" + remoteEOF + "'\n" +
		trimEnd(text) + "\n" + remoteEOF + "\nif cmp -s \"$F.new\" \"$F\" 2>/dev/null; then rm -f \"$F.new\"; else mv \"$F.new\" \"$F\"; fi\n" +
		chmod + "printf 'AM_AGENT_MD_OK\\n'\n"
}

func CodexProfileName(botID string) string {
	id := strings.Map(func(c rune) rune {
		if c < 128 && (isLower(byte(c)|0x20) || isDigit(byte(c))) || c == '_' || c == '-' {
			return c
		}
		return '_'
	}, botID)
	return "am-bot-" + id
}

func (d Deps) localProfileSnapshot(ctx context.Context, path string) (string, *ProfileError) {
	data, err := d.FS.ReadFile(ctx, path, 0)
	switch {
	case err == nil && utf8.Valid(data):
		return string(data), nil
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	}
	return "", profileError(path, "無法讀取，請確認檔案權限與編碼後重試")
}

func remoteProfileReadScript(path string) string {
	return "set -eu\nF=" + hosts.SHQuote(path) + "\nif [ -e \"$F\" ]; then\n  if [ ! -f \"$F\" ] || [ ! -r \"$F\" ]; then printf 'AM_PROFILE_READ_ERROR\\n'; exit 0; fi\n  printf 'AM_PROFILE_PRESENT\\n'\n  base64 < \"$F\"\n  printf '\\nAM_PROFILE_END\\n'\nelif [ -L \"$F\" ]; then\n  printf 'AM_PROFILE_READ_ERROR\\n'\nelse\n  printf 'AM_PROFILE_MISSING\\n'\nfi\n"
}

func decodeRemoteProfile(path, reply string) (string, *ProfileError) {
	if reply == "AM_PROFILE_MISSING\n" {
		return "", nil
	}
	failed := profileError(path, "遠端讀取或傳輸失敗，請確認連線、檔案權限與編碼後重試")
	rest, ok := strings.CutPrefix(reply, "AM_PROFILE_PRESENT\n")
	if !ok {
		return "", failed
	}
	encoded, ok := strings.CutSuffix(rest, "\nAM_PROFILE_END\n")
	if !ok {
		return "", failed
	}
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(encoded), ""))
	if err != nil || !utf8.Valid(data) {
		return "", failed
	}
	return string(data), nil
}

func remoteProfileWriteScript(path, content string) string {
	temporary := path + ".tmp-" + db.NewULID()
	return "set -eu\numask 077\nF=" + hosts.SHQuote(path) + "\nT=" + hosts.SHQuote(temporary) +
		"\nmkdir -p \"$(dirname \"$F\")\"\ntrap 'rm -f \"$T\"' 0\n(set -C; : > \"$T\")\nprintf '%s' " + hosts.SHQuote(content) +
		" > \"$T\"\nif cmp -s \"$T\" \"$F\" 2>/dev/null; then rm -f \"$T\"; else mv \"$T\" \"$F\"; fi\nchmod 600 \"$F\"\nprintf 'AM_PROFILE_WRITTEN\\n'\n"
}

func (d Deps) InstallCodexProfile(ctx context.Context, bot db.Bot, project db.Project, codexHome, text string) (string, error) {
	name := CodexProfileName(bot.ID)
	err := d.editCodexProfile(ctx, project, codexHome, name, func(path, previous string) (string, *ProfileError) {
		return codexProfile(path, previous, text, codexTier(bot))
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

func (d Deps) SetCodexProfileEffort(ctx context.Context, bot db.Bot, project db.Project, codexHome string) error {
	effort := strings.ToLower(trimmedOpt(bot.Effort))
	return d.editCodexProfile(ctx, project, codexHome, CodexProfileName(bot.ID), func(path, previous string) (string, *ProfileError) {
		if effort == "" {
			return removeRootString(path, previous, codexEffortKey)
		}
		return patchRootString(path, previous, codexEffortKey, effort)
	})
}

func (d Deps) editCodexProfile(ctx context.Context, project db.Project, codexHome, name string, edit func(path, previous string) (string, *ProfileError)) error {
	path := strings.TrimRight(codexHome, "/") + "/" + name + ".config.toml"
	if project.Host == localHost {
		previous, perr := d.localProfileSnapshot(ctx, path)
		if perr != nil {
			return perr
		}
		updated, perr := edit(path, previous)
		if perr != nil {
			return perr
		}
		if previous != updated {
			err := d.FS.MkdirAll(ctx, filepath.Dir(path), 0o755)
			if err == nil {
				err = d.FS.WriteFileAtomic(ctx, path, []byte(updated), 0o600)
			}
			if err != nil {
				return profileError(path, "無法原子寫入，請確認目錄權限與可用空間後重試")
			}
		}
		return nil
	}
	shown := project.Host + ":./" + name + ".config.toml（相對 CODEX_HOME）"
	h, ok := d.Hosts.Lookup(ctx, project.Host)
	if !ok {
		return profileError(shown, "遠端主機不可用，請確認連線後重試")
	}
	reply, err := d.sshExec(ctx, h, remoteProfileReadScript(path))
	if err != nil {
		return profileError(shown, "遠端讀取或傳輸失敗，請確認連線後重試")
	}
	previous, perr := decodeRemoteProfile(shown, reply)
	if perr != nil {
		return perr
	}
	updated, perr := edit(shown, previous)
	if perr != nil {
		return perr
	}
	if previous != updated {
		reply, err := d.sshExec(ctx, h, remoteProfileWriteScript(path, updated))
		if err != nil {
			return profileError(shown, "遠端原子寫入失敗，請確認連線與目錄權限後重試")
		}
		if reply != "AM_PROFILE_WRITTEN\n" {
			return profileError(shown, "遠端寫入未確認，請檢查連線後重試")
		}
	}
	return nil
}
