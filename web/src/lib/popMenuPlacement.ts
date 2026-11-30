export type PopMenuPlacement = { align: 'left' | 'right'; up: boolean }

export function popMenuPlacement(
  anchor: { left: number; right: number; top: number },
  viewport: { width: number },
  menu: { width: number; height: number },
  margin = 8,
): PopMenuPlacement {
  const align = anchor.left + menu.width + margin <= viewport.width || anchor.right - menu.width < margin ? 'left' : 'right'
  return { align, up: anchor.top >= menu.height + margin }
}
