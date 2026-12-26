import { useStore } from "../store/store"
import { phoneBadgeCopy } from "../i18n/phoneBadge"
import { useLang, useT } from "../lib/i18n"
import "./blockedBadge.css"

export function BlockedBadge({ botId, onOpen, short }: { botId: string; short?: boolean; onOpen: () => void }) {
  const t = useT()
  const copy = phoneBadgeCopy[useLang()]
  const blocked = useStore((s) => s.runs[botId]?.agent_status === "blocked")
  if (!blocked) return null
  const label = t("需要回應")
  return (
    <button
      type="button"
      className="blocked-badge"
      aria-label={short ? label : undefined}
      title={short ? label : t("agent 停在一個要你回答的提示上，點一下開全畫面終端回答")}
      onClick={onOpen}
    >
      <span className="blocked-badge-dot" aria-hidden="true" />
      {short ? copy.reply : label}
    </button>
  )
}
