package meeting

import "errors"

var messages = map[string]string{
	"unsupported_type":        "只收 PDF、PNG、JPEG / Only PDF, PNG or JPEG",
	"decode_failed":           "圖片檔壞了，讀不出來 / The image cannot be read",
	"pdf_password":            "PDF 有密碼，請先移除 / The PDF is password protected",
	"pdf_broken":              "PDF 讀不出頁數 / The PDF cannot be read",
	"too_many_pages":          "超過 100 頁 / More than 100 pages",
	"file_too_large":          "檔案超過 50 MB / The file is over 50 MB",
	"slides_staged_by_other":  "另一顆 bot 已經備好簡報 / Another bot has a deck staged",
	"slides_none":             "沒有備好的簡報 / No deck is staged",
	"slides_disabled":         "簡報分享沒有開啟 / Slide sharing is turned off",
	"slides_other_project":    "這份簡報屬於另一個專案 / The deck belongs to another project",
	"staged_slides_changed":   "簡報已更新，請確認檔名後再按「開始分享」 / The deck was updated, check the file name and share again",
	"repeat_speak_off":        "發言是關的，沒有請它重說 / Speaking is off, nothing was asked",
	"repeat_waiting":          "已經在等它重說 / A repeat is already waiting",
	"repeat_not_latest":       "只能重說最新的一句 / Only the latest answer can be repeated",
	"repeat_not_needed":       "這一句已經播出 / That answer was played",
	"repeat_speaking":         "它正在說話，請等一下再按 / The bot is speaking, try again in a moment",
	"repeat_reconnecting":     "聲音正在重新接上，請稍後再按 / Audio is reconnecting, try again shortly",
	"repeat_unavailable":      "請它重說的聲音還沒準備好 / The repeat request sound is not ready",
	"meeting_not_due":         "會議未核准或未到加入時間 / Meeting not approved or not due",
	"meeting_turn_timeout":    "Bot 的回合在 90 秒內未結束 / The bot was still working after 90 seconds",
	"bad_link":                "會議連結無效 / Invalid meeting link",
	"bad_password":            "會議密碼無效 / Invalid meeting password",
	"bad_name":                "會議裡的名字無效 / Invalid name for the meeting",
	"busy":                    "另一場會議尚未結束 / Another meeting is open",
	"no_browser":              "沒有可用的瀏覽器 / No meeting browser available",
	"browser_failed":          "無法啟動會議瀏覽器 / Browser startup failed",
	"leftover_browser":        "前一個瀏覽器尚未關閉 / Previous browser still open",
	"page_failed":             "無法載入會議頁面 / Meeting page failed to load",
	"form_changed":            "會議表單已變更 / Meeting form changed",
	"refused":                 "加入遭拒，請確認會議是否開放訪客、密碼是否正確，或是否卡在等候室 / Join refused: check whether guest access is open, the password is correct, or a waiting room requires approval",
	"guest_disabled":          "訪客無法加入，請開放訪客或手動處理 / Guests cannot join; enable guest access or handle manually",
	"no_audio":                "會議沒有語音連線 / No meeting audio connection",
	"cancelled":               "已取消加入 / Join cancelled",
	"insecure_page":           "會議頁面不安全 / Insecure meeting page",
	"participant_left":        "獨處等候時間已到 / Time alone elapsed",
	"page_reloaded":           "會議頁面已重載 / Meeting page reloaded",
	"connection_lost":         "會議連線中斷 / Meeting connection lost",
	"browser_gone":            "瀏覽器已關閉 / Meeting browser closed",
	"watchdog":                "會議頁面失去回應 / Meeting heartbeat lost",
	"left":                    "已離開會議 / Left meeting",
	"meeting_changed":         "會議的情況剛剛變了，這次沒有打開任何開關，請看現在的狀態再按一次 / The meeting has just changed, nothing was turned on; check the present state and press again",
	"deck_changed":            "簡報已換過一組，請重新上傳 / The slide set was replaced; please upload again",
	"meeting_other_bot":       "只有這個專案的總管或專家可以加入會議 / Only the manager or specialists of this project can join a meeting",
	"call_busy":               "通話忙碌中 / Call busy",
	"call_lost":               "與 Bot 的通話中斷 / The call to the bot was lost",
	"call_not_connected":      "Bot 的通話無法連線 / The call to the bot did not connect",
	"call_ending":             "上一通通話還沒結束 / The previous call is still ending",
	"hangup":                  "與 Bot 的通話已掛斷 / The call to the bot was hung up",
	"bad_audio":               "語音資料異常 / Bad audio",
	"bot_not_running":         "Bot 沒有在執行 / The bot is not running",
	"bot_dialog":              "Bot 的畫面有待回答的對話框 / A dialog is open in the bot's window",
	"bot_draft":               "Bot 的輸入列有未送出的文字 / The bot's input line holds unsent text",
	"bot_not_supported":       "這個 Bot 不能通話 / This bot cannot take calls",
	"bot_needs_restart":       "Bot 要重新啟動後才能通話 / The bot needs a restart before it can take calls",
	"cleanup_failed":          "會議清理失敗 / Meeting cleanup failed",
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
	"bot_stopped":             "Bot 已停止 / The bot stopped",
	"bot_screen_prompt":       "Bot 的畫面需要回應 / The bot's window asks for an answer",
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
		case "left":
			reason, p = "left_by_user", nil
		case "timeout":
			reason, p = "time_over", nil
		}
	}
	s.leave(r, reason, p)
}
