let quiet = false

export function focusQuietly(el: HTMLElement | null | undefined) {
  if (!el) return
  quiet = true
  try {
    el.focus()
  } finally {
    quiet = false
  }
}

export const isQuietFocus = (): boolean => quiet
