import { useLayoutEffect, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { previewPlacement, type OutboxRow } from "../lib/outboxList"
import { useT } from "../lib/i18n"
import { useOutboxImageUrl } from "./useOutboxFiles"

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
  const { ready, url } = useOutboxImageUrl(botId, row)
  const [loadedTick, setLoadedTick] = useState(0)
  const boxRef = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState(() =>
    previewPlacement(anchor, maxBox(), { width: window.innerWidth, height: window.innerHeight }),
  )

  useLayoutEffect(() => {
    const el = boxRef.current
    if (!el) return
    const update = () => {
      const r = el.getBoundingClientRect()
      setPos(
        previewPlacement(
          anchor,
          { width: r.width || maxBox().width, height: r.height || maxBox().height },
          { width: window.innerWidth, height: window.innerHeight },
        ),
      )
    }
    update()
    if (typeof ResizeObserver === "undefined") return
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => ro.disconnect()
  }, [anchor, ready, url, loadedTick])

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
      ) : url ? (
        <img src={url} alt={row.name} style={{ maxWidth: box.width - 12, maxHeight: box.height - 12 }} onLoad={() => setLoadedTick((n) => n + 1)} />
      ) : (
        <span className="outbox-preview-note">{t("預覽載不出來")}</span>
      )}
    </div>,
    document.body,
  )
}
