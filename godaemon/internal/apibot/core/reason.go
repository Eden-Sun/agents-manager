package core

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func optAny(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func FormatHTTPFailureReason(status uint16, kind, message, requestID *string) string {
	if kind == nil && message == nil && requestID == nil {
		return fmt.Sprintf("api_http_%d", status)
	}
	payload, err := serdejson.MarshalSortedString(map[string]any{
		"type":       optAny(kind),
		"message":    optAny(message),
		"request_id": optAny(requestID),
	})
	if err != nil {
		return fmt.Sprintf("api_http_%d", status)
	}
	return fmt.Sprintf("api_http_%d:%s", status, payload)
}

func FormatStreamAbortReason(kind, message *string) string {
	if kind == nil && message == nil {
		return "api_stream_aborted"
	}
	payload, err := serdejson.MarshalSortedString(map[string]any{
		"type":    optAny(kind),
		"message": optAny(message),
	})
	if err != nil {
		return "api_stream_aborted"
	}
	return "api_stream_aborted:" + payload
}

func APIErrorReason(e APIError) string {
	switch e.Code {
	case CodeRateLimited:
		return "api_rate_limited"
	case CodeHTTP:
		return FormatHTTPFailureReason(e.Status, e.Kind, e.Message, e.RequestID)
	case CodeStreamAborted:
		return FormatStreamAbortReason(e.Kind, e.Message)
	case CodeTimeout:
		return "api_timeout"
	case CodeTransportUnknown:
		return "api_transport_unknown"
	case CodeTooLarge, CodeInvalidResponse:
		return "api_invalid_response"
	case CodeInvalidResponseDetail:
		return "api_invalid_response:" + e.Detail
	case CodeInvalidRequest, CodeCancelled:
		return "api_invalid_request"
	default:
		return "api_invalid_request"
	}
}

func jsonField(obj map[string]any, key string) (string, bool) {
	v, ok := obj[key].(string)
	return v, ok
}

func FailureExplanation(reason string) string {
	if rest, ok := strings.CutPrefix(reason, "api_total_cap_reached:cap="); ok {
		if cap, spent, found := strings.Cut(rest, ":spent="); found {
			return fmt.Sprintf("已達總花費上限 $%s（已花 $%s）", cap, spent)
		}
	}
	if rest, ok := strings.CutPrefix(reason, "api_stream_aborted"); ok {
		var detail map[string]any
		if j, found := strings.CutPrefix(rest, ":"); found {
			if v, err := serdejson.DecodeAny(j); err == nil {
				detail, _ = v.(map[string]any)
			}
		}
		field := func(k string) (string, bool) {
			v, ok := jsonField(detail, k)
			return v, ok && v != ""
		}
		out := "Anthropic API 在串流中途回報錯誤，這一次請求可能已部分產生並計費"
		if kind, ok := field("type"); ok {
			out += "（" + kind
			if msg, ok := field("message"); ok {
				out += "：" + msg + "）"
			} else {
				out += "）"
			}
		}
		return out + "。"
	}
	if rest, ok := strings.CutPrefix(reason, "api_http_"); ok {
		statusStr, jsonStr, hasJSON := strings.Cut(rest, ":")
		status, statusErr := strconv.ParseUint(statusStr, 10, 16)
		if hasJSON {
			if v, err := serdejson.DecodeAny(jsonStr); err == nil {
				if obj, ok := v.(map[string]any); ok {
					var parts []string
					if kind, ok := jsonField(obj, "type"); ok {
						parts = append(parts, kind)
					}
					if msg, ok := jsonField(obj, "message"); ok {
						parts = append(parts, msg)
					}
					if rid, ok := jsonField(obj, "request_id"); ok {
						parts = append(parts, "request-id: "+rid)
					}
					if len(parts) > 0 {
						st := ""
						if statusErr == nil {
							st = fmt.Sprintf("（HTTP %d）", status)
						}
						return "Anthropic API 回了錯誤狀態碼" + st + "：" + strings.Join(parts, " - ") + "。"
					}
				}
			}
		}
		if statusErr == nil {
			return fmt.Sprintf("Anthropic API 回了錯誤狀態碼（HTTP %d）。", status)
		}
		return "Anthropic API 回了錯誤狀態碼。"
	}
	if rest, ok := strings.CutPrefix(reason, "api_invalid_response:"); ok {
		if sub, ok := strings.CutPrefix(rest, "untrusted_usage: "); ok {
			return "API 回應的用量欄位無法驗證：" + sub + "，已停止。"
		}
		if sub, ok := strings.CutPrefix(rest, "content: "); ok {
			return "API 回應的內容無法驗證：" + sub + "，已停止。"
		}
		return "API 回應無法驗證：" + rest + "，已停止。"
	}
	if rest, ok := strings.CutPrefix(reason, "turn_timeout:"); ok {
		return "這一回合超過時間上限 " + rest + " 秒，連收尾都沒做完，已中止。時間上限可在 claude-api 設定（狀態列的「回合時間」）調整。"
	}
	if rest, ok := strings.CutPrefix(reason, "api_provider_init_failed:"); ok {
		return "模型供應商的設定無法使用（" + rest + "），這一則沒有送出，也沒有計費；請檢查 bot 的模型與強度後再送。"
	}
	if text, ok := explanations[reason]; ok {
		return text
	}
	return "原因未知。"
}

var explanations = map[string]string{
	"api_total_cap_reached":            "已達總花費上限。",
	"api_bot_turn_cost_cap_exceeded":   "這一回合累計花費加上下一次請求的預留額，會超過單回合成本上限（max_turn_cost_microusd），所以沒有送出請求。",
	"api_bot_hourly_limit_reached":     "過去一小時的請求數已達上限（max_requests_per_hour，只限非使用者發起的回合），所以沒有送出請求。",
	"api_bot_key_unavailable":          "讀不到 API key（[claude_api] key_file），所以沒有送出請求。",
	"api_bot_quote_refused":            "請求無法估價（超過上下文上限或含未核准的欄位），所以沒有送出請求。",
	"api_bot_max_calls_reached":        "這一回合的 API 呼叫次數已達上限（max_api_calls_per_turn）。",
	"turn_timeout":                     "這一回合超過時間上限，連收尾都沒做完，已中止。時間上限可在 claude-api 設定（狀態列的「回合時間」）調整。",
	"max_tokens":                       "回覆在輸出 token 上限被截斷。",
	"unknown_stop":                     "模型以未知的原因停止。",
	"pending_unknown":                  "上一次請求的送達與計費無法確認，為了避免重複計費已停止；請退役這個對話後再試。",
	"journal":                          "對話狀態無法寫入，已停止。",
	"checkpoint_provider_mismatch":     "對話紀錄與目前的供應商不符，已停止（沒有寫入）。",
	"checkpoint_serialize":             "對話紀錄無法編碼，已停止（沒有送出請求）。",
	"checkpoint_too_large":             "對話紀錄超過儲存上限，已停止（沒有送出請求）；請開新的對話。",
	"pending_state_changed":            "上一次請求尚未結束，對話內容不能改動，已停止（沒有送出請求）。",
	"encode_failed":                    "請求無法編碼（對話內容或工具配對不合法），所以沒有送出請求。",
	"invalid_quote":                    "請求無法估價（超過上下文上限或含未核准的欄位），所以沒有送出請求。",
	"attempt_exists":                   "這一次請求的紀錄已存在，為了避免重複計費已停止。",
	"response_transition_mismatch":     "回應與對話紀錄對不上，已停止（沒有寫入）。",
	"fence_mismatch":                   "這個回合已被取代或退役（世代不符），已停止。",
	"stale_revision":                   "對話紀錄已被別的寫入更新，已停止；請重試。",
	"refused":                          "請求在送出前被擋下。",
	"invalid_response":                 "收到無法驗證的回應（用量或內容不合規則），已停止。",
	"api_invalid_response":             "收到無法驗證的回應（用量或內容不合規則），已停止。",
	"user_interrupted":                 "使用者強制中斷（這一回合已停止送出 API 請求）。",
	"api_rate_limited":                 "Anthropic API 回報請求過於頻繁（429）。",
	"api_timeout":                      "Anthropic API 請求逾時。",
	"api_spawn_failed":                 "這一則沒有送出：啟動這一回合時失敗，沒有交給模型，也沒有計費；請再送一次。",
	"api_bot_busy":                     "Bot 還在處理或結算上一回合，這一則沒有送出，也沒有計費；請稍後再送，一直這樣就先停止再啟動。",
	"api_bot_maintenance":              "daemon 正在維護或換版，這一則沒有送出，也沒有計費；請稍後再送。",
	"attachments_unsupported_for_kind": "這個 bot 種類不支援附件，這一則沒有送出；請移除附件後再送。",
	"api_bot_disabled":                 "API bot 沒有啟用，這一則沒有送出。",
	"openai_not_configured":            "OpenAI API 沒有啟用或沒有設定金鑰，這一則沒有送出。",
	"api_bot_config_invalid":           "API bot 的設定值不合法，這一則沒有送出。",
	"api_transport_unknown":            "與 Anthropic API 的連線中斷，無法確認請求是否送達。",
	"api_invalid_request":              "請求不合法，沒有送出。",
}
