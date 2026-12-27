package agyscreen

import (
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const dialogTailLines = 24

type Dialog int

const (
	Login Dialog = iota + 1
	ColorScheme
	Terms
	Trust
	Permission
	SettingsError
	Resume
)

func (d Dialog) Reason() string {
	if d == Login {
		return "needs_login"
	}
	return "dialog_open"
}

func (d Dialog) Label() string {
	switch d {
	case Login:
		return "agy 還沒登入：到「終端」分頁選 Google OAuth 完成登入（AG Man 不代按）"
	case ColorScheme:
		return "agy 首次啟動的色彩選擇頁：到「終端」分頁選好再送（AG Man 不代按）"
	case Terms:
		return "agy 首次啟動的「Terms of Service & Data Use」頁：預設已勾選允許 Google 使用 Interactions 資料，請本人到「終端」分頁決定（AG Man 不代按）"
	case Trust:
		return "agy 在問「要不要信任這個專案資料夾」：到「終端」分頁回答（AG Man 沒能預先信任）"
	case Permission:
		return "agy 等待工具權限確認：到「終端」分頁回答"
	case Resume:
		return "agy 的 /resume 選單開著：到「終端」分頁關閉後再送"
	case SettingsError:
		return "agy 的 settings.json 有錯誤（設定錯誤頁）：到「終端」分頁自行修正（AG Man 不代按覆寫或略過）"
	}
	return ""
}

var permissionTitles = []string{
	"run this command?",
	"allow access to this url?",
	"allow access to this file?",
	"allow calling this tool?",
	"accept this file edit?",
	"allow creation of this file?",
}

func titlePrefixChar(c rune) bool {
	if unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.Is(unicode.Other_Alphabetic, c) {
		return false
	}
	return !strings.ContainsRune("●⏺⎿•>*-\"'`", c)
}

type dialogRows []string

func (r dialogRows) title(want string) int {
	return slices.IndexFunc(r, func(row string) bool {
		pre, ok := strings.CutSuffix(row, want)
		return ok && !strings.ContainsFunc(pre, func(c rune) bool { return !titlePrefixChar(c) })
	})
}

func (r dialogRows) contains(want string) bool {
	return slices.ContainsFunc(r, func(row string) bool { return strings.Contains(row, want) })
}

func (r dialogRows) footer(text string, button func(string) bool) bool {
	last := r[max(len(r)-5, 0):]
	return slices.ContainsFunc(last, func(row string) bool {
		return strings.HasPrefix(row, "↑/↓ navigate · enter") && strings.Contains(row, text)
	}) && slices.ContainsFunc(last, button)
}

func (r dialogRows) find() (int, Dialog, bool) {
	at := r.title("select login method:")
	if at < 0 {
		at = slices.IndexFunc(r, func(row string) bool {
			return strings.HasPrefix(row, "welcome to the antigravity cli") && strings.Contains(row, "not signed in")
		})
	}
	if at >= 0 {
		return at, Login, true
	}
	if at = r.title("settings error"); at >= 0 && r.contains("exit and fix manually") {
		return at, SettingsError, true
	}
	if at = r.title("terms of service & data use"); at >= 0 {
		return at, Terms, true
	}
	if at = r.title("choose your color scheme:"); at >= 0 {
		return at, ColorScheme, true
	}
	if at = r.title("do you trust the contents of this project?"); at >= 0 && (r.contains("yes, i trust this folder") || r.contains("no, exit")) {
		return at, Trust, true
	}
	for _, t := range permissionTitles {
		if at = r.title(t); at >= 0 {
			return at, Permission, true
		}
	}
	return 0, 0, false
}

func BlockingDialog(screen string) (Dialog, bool) {
	var tail []string
	resume := false
	for _, l := range composer.Lines(screen) {
		if strings.TrimSpace(l) != "" {
			row := feedbackNorm(l)
			if strings.HasPrefix(row, "type to search conversations...") || strings.HasSuffix(row, "(type title:<query> to filter by title)") || row == "no conversations matched." {
				resume = true
			} else if isComposerRow(l) {
				resume = false
			}
			tail = append(tail, l)
		}
	}
	if resume {
		return Resume, true
	}
	tail = tail[max(len(tail)-dialogTailLines, 0):]
	rows := make(dialogRows, len(tail))
	for i, l := range tail {
		rows[i] = feedbackNorm(l)
	}
	open := !slices.ContainsFunc(tail, isComposerRow)
	if open && rows.footer("confirm", func(r string) bool { return r == "[next]" }) {
		return ColorScheme, true
	}
	if open && rows.footer("toggle", func(r string) bool { return strings.Contains(r, "[done]") }) {
		return Terms, true
	}
	at, dialog, ok := rows.find()
	if !ok || slices.ContainsFunc(tail[at+1:], isComposerRow) {
		return 0, false
	}
	return dialog, true
}
