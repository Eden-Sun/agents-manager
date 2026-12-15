package setup

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type remoteFileKind int

const (
	remoteFileMissing remoteFileKind = iota
	remoteFileSymlink
	remoteFileRegular
	remoteFileOther
)

func (d Deps) remoteRun(ctx context.Context, h Host, script string) (string, error) {
	run, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return d.sshExec(run, h, script)
}

func (d Deps) remoteStatRead(ctx context.Context, h Host, path string) (remoteFileKind, []byte, error) {
	script := "F=" + hosts.SHQuote(path) + "\n" +
		"if [ -L \"$F\" ]; then printf 'AM_SYMLINK\\n'; " +
		"elif [ -f \"$F\" ]; then if [ -r \"$F\" ]; then printf 'AM_FILE\\n'; base64 < \"$F\"; printf '\\nAM_END\\n'; else printf 'AM_OTHER\\n'; fi; " +
		"elif [ -e \"$F\" ]; then printf 'AM_OTHER\\n'; " +
		"else printf 'AM_MISSING\\n'; fi\n"
	out, err := d.remoteRun(ctx, h, script)
	if err != nil {
		return remoteFileOther, nil, err
	}
	switch {
	case strings.HasPrefix(out, "AM_MISSING\n"):
		return remoteFileMissing, nil, nil
	case strings.HasPrefix(out, "AM_SYMLINK\n"):
		return remoteFileSymlink, nil, nil
	case strings.HasPrefix(out, "AM_OTHER\n"):
		return remoteFileOther, nil, nil
	case strings.HasPrefix(out, "AM_FILE\n"):
		rest, ok := strings.CutSuffix(strings.TrimPrefix(out, "AM_FILE\n"), "\nAM_END\n")
		if !ok {
			return remoteFileOther, nil, errors.New("remote file read reply malformed")
		}
		data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(rest), ""))
		if err != nil {
			return remoteFileOther, nil, err
		}
		return remoteFileRegular, data, nil
	default:
		return remoteFileOther, nil, errors.New("remote file read reply malformed")
	}
}

func (d Deps) remoteWriteFile(ctx context.Context, h Host, path, content string) error {
	script := "set -eu\numask 077\nF=" + hosts.SHQuote(path) + "\n" +
		"mkdir -p \"$(dirname \"$F\")\"\n" +
		"T=$(mktemp \"$(dirname \"$F\")/.am-meta.XXXXXX\")\n" +
		"trap 'rm -f \"$T\"' EXIT\n" +
		"printf '%s' " + hosts.SHQuote(content) + " > \"$T\"\n" +
		"chmod 600 \"$T\"\n" +
		"mv -f \"$T\" \"$F\"\n" +
		"trap - EXIT\n" +
		"printf 'AM_META_WRITTEN\\n'\n"
	out, err := d.remoteRun(ctx, h, script)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "AM_META_WRITTEN") {
		return errors.New("remote meta file write did not confirm")
	}
	return nil
}

func (d Deps) remoteRemove(ctx context.Context, h Host, path string) error {
	_, err := d.remoteRun(ctx, h, "rm -f -- "+hosts.SHQuote(path)+"\n")
	return err
}

func claudeMetaJSONRootContent(raw []byte) (string, error) {
	root := map[string]any{"hasCompletedOnboarding": true}
	if len(raw) > 0 {
		if v, derr := serdejson.DecodeAny(string(raw)); derr == nil {
			if obj, isObj := v.(map[string]any); isObj {
				root = obj
			}
		}
	}
	root["hasCompletedOnboarding"] = true
	delete(root, "oauthAccount")
	out, err := serdejson.MarshalPrettySortedString(root)
	if err != nil {
		return "", err
	}
	return out + "\n", nil
}

func (d Deps) prepareClaudeMetaDirRemote(ctx context.Context, h Host, managed, sourceDir, home string) error {
	if _, err := d.remoteRun(ctx, h, "umask 077\nmkdir -p "+hosts.SHQuote(managed)+"\nchmod 700 "+hosts.SHQuote(managed)+"\n"); err != nil {
		return errors.New("建立 Meta API 專用 CLAUDE_CONFIG_DIR 失敗")
	}
	credPath := managed + "/.credentials.json"
	credKind, credRaw, err := d.remoteStatRead(ctx, h, credPath)
	if err != nil {
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的憑證無法確認，拒絕啟動以免 Claude 憑證被送到 Meta API")
	}
	switch credKind {
	case remoteFileMissing:
	case remoteFileSymlink:
		if err := d.remoteRemove(ctx, h, credPath); err != nil {
			return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的憑證連結無法移除，拒絕啟動")
		}
	case remoteFileRegular:
		if !onlyMCPCredentialsBytes(credRaw) {
			return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的 .credentials.json 含 MCP 以外的登入，拒絕啟動以免 Claude 憑證被送到 Meta API")
		}
	case remoteFileOther:
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的 .credentials.json 無法確認內容，拒絕啟動以免 Claude 憑證被送到 Meta API")
	}
	jsonPath := managed + "/.claude.json"
	jsonKind, jsonRaw, err := d.remoteStatRead(ctx, h, jsonPath)
	if err != nil {
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 的 .claude.json 無法寫入，拒絕啟動")
	}
	if jsonKind == remoteFileSymlink {
		if err := d.remoteRemove(ctx, h, jsonPath); err != nil {
			return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的 .claude.json 連結無法移除，拒絕啟動")
		}
		jsonRaw = nil
	} else if jsonKind != remoteFileRegular {
		jsonRaw = nil
	}
	content, err := claudeMetaJSONRootContent(jsonRaw)
	if err != nil {
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 的 .claude.json 無法寫入，拒絕啟動")
	}
	if err := d.remoteWriteFile(ctx, h, jsonPath, content); err != nil {
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 的 .claude.json 無法寫入，拒絕啟動")
	}
	if sourceDir != "" && sourceDir != managed {
		d.copySanitizedClaudeSettingsRemote(ctx, h, managed, sourceDir)
		d.linkClaudeMetaDirsRemote(ctx, h, managed, sourceDir)
	}
	d.preserveDefaultClaudeConfigRemote(ctx, h, managed, home)
	return nil
}

func (d Deps) copySanitizedClaudeSettingsRemote(ctx context.Context, h Host, managed, sourceDir string) {
	dst := managed + "/settings.json"
	var prevRaw, srcRaw []byte
	if kind, data, err := d.remoteStatRead(ctx, h, dst); err == nil && kind == remoteFileRegular {
		prevRaw = data
	}
	if kind, data, err := d.remoteStatRead(ctx, h, sourceDir+"/settings.json"); err == nil && kind == remoteFileRegular {
		srcRaw = data
	}
	out, ok := sanitizeClaudeMetaSettings(prevRaw, srcRaw)
	if !ok {
		logger.Warn("claude settings.json on the remote host could not be sanitized; keeping the previous Meta API config dir settings")
		return
	}
	if err := d.remoteWriteFile(ctx, h, dst, string(out)); err != nil {
		logger.Warn("sanitized claude settings could not be copied into the Meta API config dir on the remote host", "error", err)
	}
}

func (d Deps) linkClaudeMetaDirsRemote(ctx context.Context, h Host, managed, sourceDir string) {
	script := ""
	for _, name := range []string{"skills", "commands", "rules"} {
		src := sourceDir + "/" + name
		dst := managed + "/" + name
		script += "if [ -e " + hosts.SHQuote(src) + " ] && [ ! -e " + hosts.SHQuote(dst) + " ] && [ ! -L " + hosts.SHQuote(dst) + " ]; then ln -s " + hosts.SHQuote(src) + " " + hosts.SHQuote(dst) + "; fi\n"
	}
	if _, err := d.remoteRun(ctx, h, script); err != nil {
		logger.Warn("claude skills/commands links could not be created in the Meta API config dir on the remote host", "error", err)
	}
}
