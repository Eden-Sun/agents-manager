import { sendTurnNow } from '../api'
import { ApiError } from '../api/types'
import { t } from '../lib/i18n'
import { prependDraft } from './queuedSend'
import { useStore } from './store'

export type QueuedInsertOutcome = 'sent' | 'requeued' | 'restored' | 'refused'

export async function insertQueuedNow(botId: string, turnId: string, runId: string): Promise<QueuedInsertOutcome> {
  const store = useStore.getState()
  try {
    await sendTurnNow(turnId, runId)
    await store.loadMessages(botId)
    return 'sent'
  } catch (e) {
    const body = (e instanceof ApiError ? e.body : {}) as { reason?: string; requeued?: boolean; text?: unknown; detail?: unknown }
    const conflict = e instanceof ApiError && e.status === 409
    const detail = typeof body.detail === 'string' ? body.detail : e instanceof Error ? e.message : String(e)
    let outcome: QueuedInsertOutcome = 'refused'
    if (conflict && body.reason === 'send_now_failed' && body.requeued === false && typeof body.text === 'string') {
      const key = `bot:${botId}` as const
      store.setDraft(key, prependDraft(body.text, useStore.getState().drafts[key] ?? ''))
      store.setDraftCursor(key, body.text.length)
      store.notify('error', t('沒能插隊送出（{reason}），訊息已放回輸入框', { reason: detail }))
      outcome = 'restored'
    } else if (conflict && body.reason === 'send_now_failed') {
      store.notify('error', t('沒能插隊送出（{reason}），訊息照舊排隊', { reason: detail }))
      outcome = 'requeued'
    } else if (conflict && body.reason === 'send_now_refused' && typeof (body as { send_now_message?: unknown }).send_now_message === 'string') {
      store.notify('info', (body as { send_now_message: string }).send_now_message)
    } else if (conflict) {
      store.notify('info', t('這則已經不在排隊了，或 Bot 換了一輪：{reason}', { reason: detail }))
    } else {
      store.notify('error', t('沒能插隊送出：{reason}', { reason: detail }))
    }
    await Promise.all([store.refreshState(), store.loadMessages(botId)])
    return outcome
  }
}
