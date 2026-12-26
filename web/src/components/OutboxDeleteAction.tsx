import { useEffect, useId, useRef, useState } from 'react'
import type { OutboxRow } from '../lib/outboxList'
import type { OutboxDeleteFailure } from './useOutboxFiles'
import { ApiError } from '../api/types'
import { getLangPref, langFromSearch, useT } from '../lib/i18n'
import './outboxDeleteAction.css'

const TRASH_ICON = (
  <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.25" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M2.5 4.5h11m-7.5 0V2.75h4V4.5m2 0-.5 8.75h-7L4.5 4.5m2.5 2.5v3.75M9.5 7v3.75" />
  </svg>
)

function useLabels(file: OutboxRow) {
  const t = useT()
  const { name, ownerName: owner } = file
  const locale = getLangPref() === 'system' && typeof window !== 'undefined' && !langFromSearch(window.location.search)
    ? (navigator.languages?.[0] ?? navigator.language)
    : ''
  if (/^ja(?:-|$)/i.test(locale)) {
    return {
      lang: 'ja', open: `${name} を削除`, remove: '削除', cancel: 'キャンセル', pending: '削除中…',
      question: owner ? `${owner} のファイル「${name}」を削除しますか？` : `「${name}」を削除しますか？`,
      copies: (files: string) => `次のコピーも削除します。 ${files}`,
      copy: (owner: string, name: string) => `${owner} の「${name}」`,
      shared: '共有ページからも削除されます。',
      failed: (reason: string) => `削除できませんでした。 ${reason}`,
      changed: 'ファイルが変更されました。再読み込みしてからやり直してください。',
      offline: 'リモートホストに接続できません。',
      untrusted: '安全なファイルであることを確認できません。',
      unavailable: 'リモートホストで安全な削除を利用できません。',
    }
  }
  if (/^zh-(?:hans|cn|sg)(?:-|$)/i.test(locale)) {
    return {
      lang: 'zh-Hans', open: `删除 ${name}`, remove: '删除', cancel: '取消', pending: '正在删除…',
      question: owner ? `删除 ${owner} 的文件「${name}」？` : `删除「${name}」？`,
      copies: (files: string) => `也会删除这些副本：${files}`,
      copy: (owner: string, name: string) => `${owner} 的「${name}」`,
      shared: '该文件也会从分享页面移除。',
      failed: (reason: string) => `删除失败：${reason}`,
      changed: '文件已被替换，请刷新后重试。',
      offline: '远程主机无法连接。',
      untrusted: '无法验证文件是否安全。',
      unavailable: '远程主机无法执行安全删除。',
    }
  }
  return {
    lang: undefined,
    open: t('刪除 {name}', { name }),
    remove: t('刪除'),
    cancel: t('取消'),
    pending: t('刪除中…'),
    question: owner ? t('刪除 {owner} 的檔案「{name}」？', { owner, name }) : t('刪除「{name}」？', { name }),
    copies: (files: string) => t('也會一併刪除這些副本：{files}', { files }),
    copy: (owner: string, name: string) => t('{owner} 的「{name}」', { owner, name }),
    shared: t('這個檔案也會從分享頁面移除。'),
    failed: (reason: string) => t('刪除失敗：{reason}', { reason }),
    changed: t('檔案已被替換，請重新讀取後再試。'),
    offline: t('遠端主機無法連線。'),
    untrusted: t('無法驗證檔案是否安全。'),
    unavailable: t('遠端主機無法執行安全刪除。'),
  }
}

export function OutboxDeleteConfirm({ id, file, botName, disabled, remove, onCancel }: {
  id: string
  file: OutboxRow
  botName: string
  disabled?: boolean
  remove: (file: OutboxRow) => Promise<OutboxDeleteFailure[]>
  onCancel: () => void
}) {
  const labels = useLabels(file)
  const copyLabel = (copy: OutboxRow['copies'][number]) => labels.copy(copy.ownerName ?? copy.owner ?? botName, copy.name)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const cancelButton = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    cancelButton.current?.focus()
  }, [])

  const submitRemoval = async () => {
    setPending(true)
    setError(null)
    try {
      const failures = await remove(file)
      if (failures.length === 0) return
      const details = failures.map(({ file: copy, error }) => {
        const reason = error instanceof ApiError ? error.body.reason : undefined
        const detail = reason === 'outbox_file_changed' ? labels.changed
          : reason === 'outbox_remote_unreachable' ? labels.offline
          : reason === 'outbox_untrusted' ? labels.untrusted
          : reason === 'outbox_remote_delete_unavailable' ? labels.unavailable
          : error instanceof Error ? error.message : String(error)
        return `${copyLabel(copy)} · ${detail}`
      })
      setError(labels.failed(details.join(' / ')))
    } finally {
      setPending(false)
    }
  }

  return (
    <div
      id={id}
      className="outbox-delete-confirm"
      lang={labels.lang}
      onKeyDown={(event) => {
        if (event.key !== 'Escape' || pending) return
        event.stopPropagation()
        onCancel()
      }}
    >
      <p>{labels.question}{file.copies.some((copy) => copy.kept) ? ` ${labels.shared}` : ''}</p>
      {file.copies.length > 1 && <p>{labels.copies(file.copies.slice(1).map(copyLabel).join(' / '))}</p>}
      {error && <p className="outbox-delete-error" role="alert">{error}</p>}
      <div className="outbox-delete-actions">
        <button type="button" className="btn btn-sm" disabled={pending} ref={cancelButton} onClick={onCancel}>{labels.cancel}</button>
        <button type="button" className="btn btn-sm outbox-delete-destructive" disabled={pending || disabled} onClick={() => void submitRemoval()}>
          {pending ? labels.pending : labels.remove}
        </button>
      </div>
    </div>
  )
}

export function OutboxDeleteTrigger({ file, className, active, controlsId, disabled, onClick, buttonRef }: {
  file: OutboxRow
  className?: string
  active?: boolean
  controlsId?: string
  disabled?: boolean
  onClick: () => void
  buttonRef?: (el: HTMLButtonElement | null) => void
}) {
  const labels = useLabels(file)
  return (
    <button
      type="button"
      ref={buttonRef}
      className={className ? `icon-btn outbox-delete-button ${className}` : 'icon-btn outbox-delete-button'}
      lang={labels.lang}
      aria-label={labels.open}
      aria-expanded={Boolean(active)}
      aria-controls={active ? controlsId : undefined}
      title={labels.open}
      disabled={disabled || active}
      onPointerDown={(e) => e.stopPropagation()}
      onClick={onClick}
    >
      {TRASH_ICON}
    </button>
  )
}

export function OutboxDeleteAction({ file, botName, disabled, remove, onOpen }: {
  file: OutboxRow
  botName: string
  disabled?: boolean
  remove: (file: OutboxRow) => Promise<OutboxDeleteFailure[]>
  onOpen?: () => void
}) {
  const id = useId()
  const [confirming, setConfirming] = useState(false)
  const trigger = useRef<HTMLButtonElement | null>(null)
  const restoreFocus = useRef(false)

  useEffect(() => {
    if (!confirming && restoreFocus.current) {
      restoreFocus.current = false
      trigger.current?.focus()
    }
  }, [confirming])

  const cancel = () => {
    restoreFocus.current = true
    setConfirming(false)
  }

  return <>
    <OutboxDeleteTrigger
      file={file}
      active={confirming}
      controlsId={id}
      disabled={disabled}
      buttonRef={(el) => { trigger.current = el }}
      onClick={() => { onOpen?.(); setConfirming(true) }}
    />
    {confirming && (
      <OutboxDeleteConfirm
        key={file.key}
        id={id}
        file={file}
        botName={botName}
        disabled={disabled}
        remove={remove}
        onCancel={cancel}
      />
    )}
  </>
}
