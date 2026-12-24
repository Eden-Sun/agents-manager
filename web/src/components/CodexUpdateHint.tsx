import { useState } from 'react'
import { answerCodexUpdate, isCodexUpdateMenu, parseCodexUpdatePrompt } from '../lib/codexUpdatePrompt'
import { runPin } from '../lib/runPin'
import { isRunMismatch, projectHostName, useStore } from '../store/store'
import { UpdateChangelog } from './UpdateChangelog'
import { useT } from '../lib/i18n'

export function CodexUpdateHint({
  botId,
  text,
  onAnswered,
  runId,
}: {
  botId: string
  text: string | null | undefined
  onAnswered?: () => void
  runId?: string | null
}) {
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const host = useStore((s) => projectHostName(s, bot?.project_id ?? null))
  const readTerminal = useStore((s) => s.readTerminal)
  const sendKeys = useStore((s) => s.sendKeys)
  const t = useT()
  const restarted = t('bot 重啟過了，這個答案沒有送出（之後的步驟也停了）；已重新讀取目前的問題，請再答一次。')
  const notSent = t('按鍵沒有送出去，請查看終端位置後再試。')
  const [showLog, setShowLog] = useState(false)
  const [busy, setBusy] = useState<string | null>(null)
  const [note, setNote] = useState<string | null>(null)
  const update = bot?.kind === 'codex' ? parseCodexUpdatePrompt(text) : null
  const updateMenu = Boolean(update && isCodexUpdateMenu(text))
  const canSkipVersion = updateMenu && isCodexUpdateMenu(text, '3')

  const answer = (key: '1' | '2' | '3') => {
    if (busy || !update || !isCodexUpdateMenu(text, key)) return
    setBusy(key)
    setNote(null)
    const pin = runPin(
      () => readTerminal(botId, 'visible', 60),
      () => useStore.getState().runs[botId]?.id,
      { from: runId, onStale: () => void useStore.getState().refreshState() },
    )
    void answerCodexUpdate(
      {
        read: () => pin.read(),
        press: (keys) => sendKeys(botId, keys, pin.id()),
      },
      update,
      key,
    )
      .then((r) => setNote(pin.changed() ? restarted : r))
      .catch((e: unknown) => setNote(isRunMismatch(e) ? restarted : notSent))
      .finally(() => {
        setBusy(null)
        onAnswered?.()
      })
  }

  if (!update) return null
  return (
    <div className="blocked-modal-update">
      <button type="button" className="mini-btn" onClick={() => setShowLog((v) => !v)}>
        {showLog ? t('收起 changelog') : t('先看改了什麼')}
      </button>
      {updateMenu ? (
        <>
          <button type="button" className="mini-btn" disabled={busy !== null} title={t('送出 1：現在更新（codex 會自己跑安裝指令）')} onClick={() => answer('1')}>
            {t('1 更新')}
          </button>
          <button type="button" className="mini-btn" disabled={busy !== null} title={t('送出 2：這次跳過，下次還會問')} onClick={() => answer('2')}>
            {t('2 跳過')}
          </button>
          {canSkipVersion ? (
            <button type="button" className="mini-btn" disabled={busy !== null} title={t('送出 3：跳過這一版，出更新的版本才再問')} onClick={() => answer('3')}>
              {t('3 跳過這版')}
            </button>
          ) : null}
        </>
      ) : null}
      <span className="hint">
        {}
        codex {update.from ? `${update.from} → ${update.to}` : update.to}：{updateMenu ? t('按 1 更新前先看新版的 release notes。') : t('目前沒有對應的互動選單，只能查看新版 release notes。')}
      </span>
      {note ? (
        <span className="hint bc-note" role="status">
          {t.tr(note)}
        </span>
      ) : null}
      {showLog ? <UpdateChangelog kind="codex" host={host} from={update.from} to={update.to} /> : null}
    </div>
  )
}
