import { useEffect, useLayoutEffect, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { blobForOutboxRow } from "../lib/outboxPreviewCache"
import { previewPlacement, type OutboxRow } from "../lib/outboxList"
import { useT } from "../lib/i18n"

function maxBox() {
  return { width: Math.min(520, window.innerWidth - 16), height: Math.min(640, window.innerHeight - 16) }
}

export function OutboxImagePreview({
  botId,
  row,
  anchor,
}: {
  botId: string
  row: OutboxRow
  anchor: DOMRect
}) {
  const t = useT()
  const [src, setSrc] = useState<{ key: string; url: string | null }>({ key: "", url: null })
  const key = `${botId}/${row.key}/${row.modified}`
  const boxRef = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState(() =>
    previewPlacement(anchor, maxBox(), { width: window.innerWidth, height: window.innerHeight }),
  )

  useEffect(() => {
    let alive = true
    const lease = blobForOutboxRow(botId, row)
    lease.url.then(
      (url) => alive && setSrc({ key, url }),
      () => alive && setSrc({ key, url: null }),
    )
    return () => {
      alive = false
      lease.release()
    }
  }, [botId, row, key])

  useLayoutEffect(() => {
    const el = boxRef.current
    if (!el) return
    const r = el.getBoundingClientRect()
    setPos(
      previewPlacement(
        anchor,
        { width: r.width || maxBox().width, height: r.height || maxBox().height },
        { width: window.innerWidth, height: window.innerHeight },
      ),
    )
  }, [anchor, src])

  const ready = src.key === key
  const box = maxBox()
  return createPortal(
    <div
      ref={boxRef}
      className="outbox-preview"
      style={{ left: pos.left, top: pos.top, maxWidth: box.width, maxHeight: box.height }}
      role="tooltip"
    >
      {!ready ? (
        <span className="outbox-preview-note">{t("載入預覽…")}</span>
      ) : src.url ? (
        <img src={src.url} alt={row.name} style={{ maxWidth: box.width - 12, maxHeight: box.height - 12 }} onLoad={() => setSrc((s) => ({ ...s }))} />
      ) : (
        <span className="outbox-preview-note">{t("預覽載不出來")}</span>
      )}
    </div>,
    document.body,
  )
}
