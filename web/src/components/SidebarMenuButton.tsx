import { usePhonePage } from '../hooks/useMediaQuery'
import { useT } from '../lib/i18n'
import { heldByPhone, useDeployWait } from '../store/deployWait'
import { MenuIcon } from './Icons'
import './sidebarMenuButton.css'

export function SidebarMenuButton({ onClick, className = 'btn menu-btn icon-tip' }: { onClick?: () => void; className?: string }) {
  const t = useT()
  const phone = usePhonePage()
  const held = useDeployWait((s) => heldByPhone(s.wait))
  const update = phone && held
  const label = update ? t('開啟側邊欄，有新版本可更新') : t('開啟側邊欄')
  return (
    <button type="button" className={className} onClick={onClick} aria-label={label} data-tip={className.includes('icon-tip') ? label : undefined}>
      <MenuIcon />
      {update ? (
        <span className="menu-update-mark" aria-hidden="true">
          ↑
        </span>
      ) : null}
    </button>
  )
}
