import { fetchServedScript, isStaleBundle, loadedMainScript } from './staleBundle'

const KEY = 'am.chunkReload:'
const TEXT_FIELDS =
  'textarea:not([data-draft-key], .xterm-helper-textarea), [contenteditable="true"], input:not([type="hidden"], [type="checkbox"], [type="radio"], [type="button"], [type="submit"], [type="range"], [type="file"])'

export function hasTypedText(root: ParentNode): boolean {
  return [...root.querySelectorAll<HTMLElement>(TEXT_FIELDS)].some((el) => {
    const field = el as HTMLInputElement
    return !field.readOnly && (field.value ?? el.textContent ?? '').trim() !== ''
  })
}

export function claimReload(version: string, storage: () => Storage): boolean {
  try {
    const s = storage()
    if (s.getItem(KEY + version) !== null) return false
    s.setItem(KEY + version, '1')
    return s.getItem(KEY + version) === '1'
  } catch {
    return false
  }
}

export interface ChunkReloadDeps {
  loaded: string | null
  served: () => Promise<string | null>
  blocked: () => boolean
  storage: () => Storage
  reload: () => void
  onStale?: (version: string) => void
}

export async function reloadIfStale(deps: ChunkReloadDeps): Promise<boolean> {
  const served = await deps.served()
  if (served === null || !isStaleBundle(deps.loaded, served)) return false
  if (deps.blocked() || !claimReload(served, deps.storage)) {
    deps.onStale?.(served)
    return false
  }
  deps.reload()
  return true
}

export function installChunkReload({
  page,
  blocked,
  onStale,
}: {
  page: () => string
  blocked: () => boolean
  onStale?: (version: string) => void
}): () => void {
  const loaded = loadedMainScript(document)
  let busy = false
  const onError = () => {
    if (busy) return
    busy = true
    void reloadIfStale({
      loaded,
      served: () => fetchServedScript(page()),
      blocked,
      storage: () => window.sessionStorage,
      reload: () => window.location.reload(),
      onStale,
    }).then((reloading) => {
      busy = reloading
    })
  }
  window.addEventListener('vite:preloadError', onError)
  return () => window.removeEventListener('vite:preloadError', onError)
}
