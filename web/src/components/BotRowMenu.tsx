import { useState } from 'react'
import { isApiKind } from './kindMeta'
import { anchorOf, useStore } from '../store/store'
import { ConfirmDialog } from './ConfirmDialog'
import { HeadMoreMenu } from './HeadMoreMenu'
import { handedOffReason, handedOffTo } from '../lib/handoff'
import { isChildBot } from '../lib/updateBatch'
import { useT } from '../lib/i18n'
import { autoLowPriority } from '../lib/lowPriority'
import { BotDeputyMenuItem } from './BotDeputyMenuItem'
import { BotDeleteDialog } from './BotDeleteDialog'
import { requestBotDelete } from '../lib/requestBotDelete'

export function BotRowMenu({ botId, compact }: { botId: string; compact?: boolean }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  const active = useStore((s) => {
    const r = s.runs[botId]
    return r != null && r.state !== 'stopped' && r.state !== 'exited'
  })
  const busyStart = useStore((s) => Boolean(s.busy[`start:${botId}`]))
  const handedOff = useStore((s) => handedOffTo(s.projects, s.bots.find((b) => b.id === botId)?.project_id))
  const busyClone = useStore((s) => Boolean(s.busy[`clone:${botId}`]))
  const busyFork = useStore((s) => Boolean(s.busy[`fork:${botId}`]))
  const canFork = useStore((s) => Boolean(s.runs[botId]?.native_session_id))
  const openSettings = useStore((s) => s.openSettings)
  const startBot = useStore((s) => s.startBot)
  const restartBot = useStore((s) => s.restartBot)
  const notify = useStore((s) => s.notify)
  const busyRestart = useStore((s) => Boolean(s.busy[`restart:${botId}`]))
  const cloneBot = useStore((s) => s.cloneBot)
  const forkBot = useStore((s) => s.forkBot)
  const promoteBot = useStore((s) => s.promoteBot)
  const busyPromote = useStore((s) => Boolean(s.busy[`promote:${botId}`]))
  const removeBot = useStore((s) => s.removeBot)
  const projectMode = useStore((s) => s.projects.find((p) => p.id === bot?.project_id)?.mode)
  const busyPatch = useStore((s) => Boolean(s.busy[`patch:${botId}`]))
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [cloneOpen, setCloneOpen] = useState(false)
  const [promoteOpen, setPromoteOpen] = useState(false)
  if (!bot) return null
  const canPauseDispatch = projectMode === 'expert' && (bot.role === 'advisor' || bot.role === 'executor' || bot.role === 'specialist')
  const paused = bot.manager_use === false

  return (
    <span className="bot-actions" onClick={(e) => e.stopPropagation()}>
      <HeadMoreMenu label={t('{name} 的操作', { name: bot.name })}>
        {bot.share_profile ? (
          <div className="head-menu-header" aria-hidden="true">
            {bot.share_profile === 'trusted'
              ? bot.share_enabled
                ? t('🔓 信任分享（分享中）')
                : t('🔓 信任分享（未分享）')
              : bot.share_enabled
                ? t('🔗 分享用（受限）（分享中）')
                : t('🔗 分享用（受限）（未分享）')}
          </div>
        ) : null}
        <button
          type="button"
          className="head-menu-item"
          role="menuitem"
          onClick={(e) => openSettings(botId, anchorOf(e.currentTarget))}
        >
          {t('設定…')}
        </button>
        {active ? null : (
          <button
            type="button"
            className="head-menu-item"
            role="menuitem"
            disabled={busyStart || handedOff != null}
            title={handedOff ? handedOffReason(handedOff) : undefined}
            onClick={() => void startBot(botId)}
          >
            {t('啟動')}
          </button>
        )}
        {}
        {active && !isChildBot(bot) && !isApiKind(bot.kind) ? (
          <button
            type="button"
            className="head-menu-item"
            role="menuitem"
            disabled={busyRestart || handedOff != null}
            title={handedOff ? handedOffReason(handedOff) : undefined}
            onClick={() => void restartBot(botId).then((ok) => ok && notify('info', t('{name} 已重新啟動', { name: bot.name })))}
          >
            {t('重新啟動')}
          </button>
        ) : null}
        {}
        {compact || bot.managed_by === 'child' ? null : (
          <button
            type="button"
            className="head-menu-item"
            role="menuitem"
            disabled={busyClone || busyFork}
            title={t('同 kind、模型、身份、人設；可選擇接續目前的對話')}
            onClick={() => setCloneOpen(true)}
          >
            {t('開同類分身…')}
          </button>
        )}
        {}
        {bot.managed_by === 'child' && bot.kind === 'claude' ? (
          <button
            type="button"
            className="head-menu-item"
            role="menuitem"
            disabled={busyPromote}
            title={t('保留同一段對話，移出母 bot、進 config.toml，之後由你直接對話')}
            onClick={() => setPromoteOpen(true)}
          >
            {t('升級成頂層…')}
          </button>
        ) : null}
        {bot && bot.kind === 'claude' ? (
          <button
            type="button"
            className="head-menu-item"
            role="menuitem"
            disabled={busyPatch}
            title={t('5 小時額度用完時自動送 /low-priority 以低優先權繼續（用的是週額度）')}
            onClick={() => void useStore.getState().patchBot(botId, { auto_low_priority: !autoLowPriority(bot) })}
          >
            {autoLowPriority(bot) ? t('撞 5 小時上限：自動低優先權（已開）') : t('撞 5 小時上限：自動低優先權（已關）')}
          </button>
        ) : null}
        {canPauseDispatch ? (
          <button
            type="button"
            className="head-menu-item"
            role="menuitem"
            disabled={busyPatch}
            title={paused ? t('恢復後管理者可派工、啟動或重啟此成員') : t('停派：管理者不能派工、啟動或重啟；Bot 本身不會停。')}
            onClick={() => void useStore.getState().patchBot(botId, { manager_use: paused })}
          >
            {paused ? t('恢復派工') : t('停派')}
          </button>
        ) : null}
        <BotDeputyMenuItem bot={bot} />
        <button
          type="button"
          className="head-menu-item danger"
          role="menuitem"
          onClick={() => requestBotDelete(bot, () => setDeleteOpen(true))}
        >
          {t('刪除…')}
        </button>
      </HeadMoreMenu>

      <ConfirmDialog
        open={cloneOpen}
        title={t('開同類分身')}
        body={
          <>
            {t.x('照 {name} 的設定（kind、模型、身份、人設）開一顆新的並啟動。要接續它目前的對話嗎？', {
              name: <strong>{bot.name}</strong>,
            })}
            <ul className="confirm-choices">
              <li>
                {t.x('{label}：帶著它到目前為止的完整脈絡，之後各走各的。', {
                  label: <strong>{t('接續對話（fork）')}</strong>,
                })}
              </li>
              <li>
                {t.x('{label}：從零開始。', {
                  label: <strong>{t('全新對話')}</strong>,
                })}
              </li>
            </ul>
            {canFork ? null : <p className="confirm-note">{t('這顆還沒有可以接續的對話，只能開全新的。')}</p>}
          </>
        }
        secondaryLabel={t('全新對話')}
        onSecondary={() => {
          setCloneOpen(false)
          void cloneBot(botId)
        }}
        confirmLabel={t('接續對話（fork）')}
        confirmDisabled={!canFork}
        width={380}
        onCancel={() => setCloneOpen(false)}
        onConfirm={() => {
          setCloneOpen(false)
          void forkBot(botId)
        }}
      />

      <ConfirmDialog
        open={promoteOpen}
        title={t('升級成頂層 bot')}
        body={
          <>
            {t.x('把子 agent {name} 升級成頂層 bot：會先停掉它、把對話檔複製到專案目錄，再以同一段對話重新啟動。', {
              name: <strong>{bot.name}</strong>,
            })}
            <ul className="confirm-choices">
              <li>
                {t.x('保留同一段 claude 對話（{cmd}），之後不再縮排在母 bot 底下。', {
                  cmd: <code>--resume</code>,
                })}
              </li>
              <li>{t('任何一步失敗就整個收回，不會留下兩顆。')}</li>
            </ul>
          </>
        }
        confirmLabel={t('升級')}
        width={380}
        onCancel={() => setPromoteOpen(false)}
        onConfirm={() => {
          setPromoteOpen(false)
          void promoteBot(botId)
        }}
      />

      <BotDeleteDialog botId={botId} open={deleteOpen && bot.role === 'executor'} onClose={() => setDeleteOpen(false)} />
      <ConfirmDialog
        open={deleteOpen && bot.role !== 'executor'}
        title={t('刪除 Bot')}
        body={
          <>
            {t.x('確定刪除 {name}？會停止並關閉它的終端 pane，設定從 config.toml 移除；對話紀錄會保留。', {
              name: <strong>{bot.name}</strong>,
            })}
          </>
        }
        confirmLabel={t('刪除')}
        danger
        width={340}
        onCancel={() => setDeleteOpen(false)}
        onConfirm={() => {
          setDeleteOpen(false)
          void removeBot(botId)
        }}
      />
    </span>
  )
}
