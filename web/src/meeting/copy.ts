import type { TFn } from '../lib/i18n'
import type { Meeting, MeetingState } from './types'

export function meetingStateLabel(state: MeetingState, participants: number | null, t: TFn): string {
  switch (state) {
    case 'briefing':
      return t('準備會前簡報中…')
    case 'ready':
      return t('簡報已備妥')
    case 'joining':
      return t('正在加入會議…')
    case 'in_meeting':
      return participants !== null ? t('已加入 · {n} 人', { n: participants }) : t('已加入')
    case 'leaving':
      return t('正在離開會議…')
    case 'ended':
      return t('已離開會議')
    case 'failed':
      return t('無法加入會議')
  }
}

export function meetingCodeMessage(code: string | null | undefined, t: TFn, failed = false): string {
  switch (code ?? '') {
    case 'user_left':
      return t('你已離開會議，Claude 也已自動離開。')
    case 'other_joined':
    case 'third_person':
    case 'participant_count':
    case 'unexpected_participants':
      return t('偵測到會議人數不是 2 人，已立即關閉聽取與發言並自動離開會議。')
    case 'connection_lost':
    case 'watchdog_timeout':
    case 'heartbeat_timeout':
      return t('會議連線中斷，已關閉聽取與發言並自動離開。')
    case 'time_over':
    case 'time_limit':
    case 'timeout':
      return t('已達會議時間上限，Claude 已自動離開。')
    case 'left_by_voice':
    case 'voice_leave':
      return t('已依語音指示離開會議。')
    case 'left_by_user':
    case 'manual_leave':
    case 'left':
      return t('已離開會議。')
    case 'meeting_wishes_open':
      return t('上一場會議的待辦建議還沒處理完，請先確認或關閉後再加入新會議。')
    case 'busy':
    case 'call_busy':
    case 'meeting_busy':
      return t('目前已有進行中的通話或會議，請先結束後再加入。')
    case 'invalid_link':
    case 'bad_link':
      return t('請輸入有效的 https:// 會議連結。')
    case 'password_required':
    case 'wrong_password':
      return t('會議密碼不正確或缺少密碼，請重新輸入後再試。')
    case 'briefing_failed':
      return t('無法整理會前簡報，你可以直接填寫重點後加入，或稍後再試。')
    case 'join_failed':
      return t('無法加入會議，請確認連結與密碼後再試。')
    case 'host_offline':
    case 'not_supported':
      return t('這顆 Bot 目前無法加入會議，請確認所在電腦已連線。')
    case 'browser_closed':
      return t('會議視窗已關閉，Claude 已離開會議。')
    default:
      return failed ? t('無法加入會議，請稍後再試。') : t('已離開會議。')
  }
}

export function meetingReasonMessage(meeting: Pick<Meeting, 'state' | 'error' | 'end_reason'>, t: TFn): string {
  const code = meeting.error?.code || meeting.end_reason || ''
  return meetingCodeMessage(code, t, meeting.state === 'failed')
}

export function formatRemainingTime(endsAt: string | null, nowMs: number, t: TFn): string | null {
  if (!endsAt) return null
  const target = Date.parse(endsAt)
  if (Number.isNaN(target)) return null
  const secs = Math.max(0, Math.ceil((target - nowMs) / 1000))
  const m = Math.floor(secs / 60)
  const s = secs % 60
  return t('剩 {clock}', { clock: `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}` })
}
