package meeting

import "errors"

var messages = map[string]string{
	"bad_link":                "會議連結無效 / Invalid meeting link",
	"bad_password":            "會議密碼無效 / Invalid meeting password",
	"bad_name":                "訪客名稱無效 / Invalid guest name",
	"busy":                    "另一場會議尚未結束 / Another meeting is open",
	"no_browser":              "沒有可用的瀏覽器 / No meeting browser available",
	"browser_failed":          "無法啟動會議瀏覽器 / Browser startup failed",
	"leftover_browser":        "前一個瀏覽器尚未關閉 / Previous browser still open",
	"page_failed":             "無法載入會議頁面 / Meeting page failed to load",
	"form_changed":            "會議表單已變更 / Meeting form changed",
	"refused":                 "加入遭拒，請確認密碼 / Join refused, check the password",
	"no_audio":                "會議沒有語音連線 / No meeting audio connection",
	"cancelled":               "已取消加入 / Join cancelled",
	"insecure_page":           "會議頁面不安全 / Insecure meeting page",
	"count_unreadable":        "無法讀取人數 / Participant count unavailable",
	"participant_left":        "另一位參與者已離開 / Participant left",
	"other_joined":            "有其他人加入 / Another participant joined",
	"page_reloaded":           "會議頁面已重載 / Meeting page reloaded",
	"connection_lost":         "會議連線中斷 / Meeting connection lost",
	"browser_gone":            "瀏覽器已關閉 / Meeting browser closed",
	"watchdog":                "會議頁面失去回應 / Meeting heartbeat lost",
	"left":                    "已離開會議 / Left meeting",
	"guest_busy":              "訪客忙碌中 / Guest busy",
	"guest_host_offline":      "訪客主機離線 / Guest host offline",
	"guest_cli_unsupported":   "訪客版本不支援 / Unsupported guest CLI",
	"guest_not_restricted":    "無法確認訪客權限 / Guest restrictions unverified",
	"guest_not_logged_in":     "訪客尚未登入 / Guest login required",
	"guest_dialog":            "請在 Mac 上開一次 Claude 並信任會議用的資料夾 / Open Claude once on the Mac and trust the meeting folder",
	"guest_start_failed":      "無法啟動訪客 / Guest startup failed",
	"guest_gone":              "訪客已離開 / Guest disconnected",
	"briefing_empty":          "會議摘要空白 / Empty briefing",
	"briefing_too_long":       "會議摘要過長 / Briefing too long",
	"briefing_has_password":   "會前簡報裡有會議密碼，請拿掉後再加入 / The briefing contains the meeting password; remove it and join again",
	"briefing_failed":         "無法準備會議摘要 / Briefing unavailable",
	"wishes_failed":           "無法取得會後願望 / Wishes unavailable",
	"meeting_other_bot":       "只有設定裡選定的專案的總管可以加入會議 / Only the lead of the project chosen in the settings can join a meeting",
	"call_busy":               "通話忙碌中 / Call busy",
	"call_lost":               "通話已中斷 / Guest call lost",
	"call_not_connected":      "通話無法連線 / Guest call did not connect",
	"audio_failed":            "語音連線失敗 / Audio failed",
	"audio_missing":           "沒有語音裝置 / Audio unavailable",
	"mac_helper_failed":       "Mac 通話程式無法啟動 / Mac call helper failed",
	"mac_host_offline":        "Mac 離線 / Mac offline",
	"mac_blackhole_missing":   "Mac 沒有 BlackHole 2ch / BlackHole 2ch missing on the Mac",
	"mac_microphone_denied":   "Mac 未允許麥克風 / Microphone denied on the Mac",
	"mac_system_audio_denied": "Mac 未允許錄製系統聲音 / System audio denied on the Mac",
	"mac_macos_too_old":       "macOS 版本太舊 / macOS too old",
	"mac_not_apple_silicon":   "需要 Apple 晶片的 Mac / Apple silicon required",
	"mac_input_busy":          "Mac 麥克風使用中 / Mac microphone in use",
	"mac_input_refused":       "無法切換 Mac 麥克風 / Mac input refused",
	"mac_input_changed":       "Mac 麥克風設定已變更 / Mac input changed",
	"mac_device_lost":         "Mac 音訊裝置中斷 / Mac audio device lost",
	"mac_link_lost":           "與 Mac 的連線中斷 / Mac link lost",
	"timeout":                 "已達通話時限 / Call timed out",
	"bot_stopped":             "訪客已停止 / Guest stopped",
	"bot_screen_prompt":       "訪客需要回應 / Guest prompt appeared",
}

func problem(err error, fallback string) *Problem {
	var coded interface{ Problem() (string, string) }
	if errors.As(err, &coded) {
		code, _ := coded.Problem()
		if msg, ok := messages[code]; ok {
			return &Problem{code, msg}
		}
	}
	return &Problem{fallback, messages[fallback]}
}

func (s *Service) fail(r *session, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := problem(err, "connection_lost")
	reason := p.Code
	if r.view.State == InMeeting {
		switch reason {
		case "participant_left":
			reason, p = "user_left", nil
			if !r.view.Met {
				reason = "nobody_came"
			}
		case "other_joined":
			p = nil
		case "left":
			reason, p = "left_by_user", nil
		case "timeout":
			reason, p = "time_over", nil
		}
	}
	s.leave(r, reason, p)
}
