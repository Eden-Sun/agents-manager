export function dirLabel(path: string): string {
  return path.split('/').filter(Boolean).pop() ?? ''
}

export function labelAfterPick(current: string, lastAuto: string, picked: string): string {
  return !current.trim() || current === lastAuto ? dirLabel(picked) : current
}

export function projectInitial(label: string | null | undefined): string {
  return Array.from((label ?? '').trim())[0]?.toUpperCase() ?? ''
}

export function withProjectInitial(name: string, label: string | null | undefined): string {
  const initial = projectInitial(label)
  return initial && name ? `${initial}.${name}` : name
}
