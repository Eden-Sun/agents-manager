import type { Lang, LangPref } from './types'

interface LangGate {
  ready: () => boolean
  load: () => Promise<unknown>
}
let gate: LangGate = { ready: () => true, load: () => Promise.resolve() }

export function setLangGate(next: LangGate): void {
  gate = next
}

const KEY = 'am-lang'

declare global {
  // eslint-disable-next-line no-var
  var __AM_SYSTEM_LANG__: Lang | undefined
}

export function detectSystemLang(languages: readonly string[] | string | null | undefined): Lang {
  const first = typeof languages === 'string' ? languages : languages?.[0]
  return typeof first === 'string' && /^zh\b/i.test(first) ? 'zh-TW' : 'en'
}

function systemLang(): Lang {
  if (globalThis.__AM_SYSTEM_LANG__) return globalThis.__AM_SYSTEM_LANG__
  if (typeof navigator === 'undefined') return 'zh-TW'
  return detectSystemLang(navigator.languages?.length ? navigator.languages : navigator.language)
}

export function parsePref(v: string | null | undefined): LangPref {
  return v === 'zh-TW' || v === 'en' ? v : 'system'
}

export function loadLangPref(): LangPref {
  try {
    return parsePref(localStorage.getItem(KEY))
  } catch {
    return 'system'
  }
}

function saveLangPref(p: LangPref): void {
  try {
    if (p === 'system') localStorage.removeItem(KEY)
    else localStorage.setItem(KEY, p)
  } catch {
  }
}

interface State {
  pref: LangPref
  override: Lang | null
  lang: Lang
}
let state: State | null = null
const listeners = new Set<() => void>()
let inflight: Promise<void> | null = null
let onLoadFailed: (() => void) | null = null
let failurePending = false
let failedInDoc = false
let onRetryByReload: (() => void) | null = null

function resolve(pref: LangPref, override: Lang | null): Lang {
  return override ?? (pref === 'system' ? systemLang() : pref)
}

function effective(want: Lang): Lang {
  return want === 'en' && !gate.ready() ? 'zh-TW' : want
}

function paintHtmlLang(lang: Lang): void {
  if (typeof document !== 'undefined' && document.documentElement) document.documentElement.lang = lang === 'en' ? 'en' : 'zh-Hant'
}

function notify(): void {
  for (const fn of [...listeners]) fn()
}

function ensure(): State {
  if (!state) {
    const pref = loadLangPref()
    const want = resolve(pref, null)
    state = { pref, override: null, lang: effective(want) }
    paintHtmlLang(state.lang)
    if (want === 'en' && !gate.ready()) void requestEn()
  }
  return state
}

function requestEn(): Promise<void> {
  if (failedInDoc && onRetryByReload) {
    failEn()
    return Promise.resolve()
  }
  inflight ??= gate.load().then(
    () => {
      inflight = null
      applyEn()
    },
    () => {
      inflight = null
      failedInDoc = true
      failEn()
    },
  )
  return inflight
}

function applyEn(): void {
  const cur = ensure()
  if (cur.lang === 'en' || resolve(cur.pref, cur.override) !== 'en') return
  state = { ...cur, lang: 'en' }
  paintHtmlLang('en')
  notify()
}

function failEn(): void {
  const cur = ensure()
  if (resolve(cur.pref, cur.override) !== 'en') return
  if (onLoadFailed) onLoadFailed()
  else failurePending = true
}

function commit(next: Partial<State>, skipLoad = false): void {
  const cur = ensure()
  const pref = next.pref ?? cur.pref
  const override = next.override === undefined ? cur.override : next.override
  const want = resolve(pref, override)
  const lang = effective(want)
  const changed = lang !== cur.lang || pref !== cur.pref || override !== cur.override
  state = { pref, override, lang }
  paintHtmlLang(lang)
  if (changed) notify()
  if (!skipLoad && want === 'en' && !gate.ready()) void requestEn()
}

export function prepareLang(): Promise<void> {
  const cur = ensure()
  if (resolve(cur.pref, cur.override) !== 'en' || gate.ready()) return Promise.resolve()
  return requestEn()
}

export function onEnLoadFailed(fn: () => void): void {
  onLoadFailed = fn
  if (failurePending) {
    failurePending = false
    fn()
  }
}

export function onEnRetryByReload(fn: () => void): void {
  onRetryByReload = fn
}

export function getLang(): Lang {
  return ensure().lang
}
export function getLangPref(): LangPref {
  return ensure().pref
}

export function setLangPref(pref: LangPref): void {
  saveLangPref(pref)
  const reload = pref === 'en' && failedInDoc && !gate.ready() && onRetryByReload !== null
  commit({ pref, override: null }, reload)
  if (reload) onRetryByReload?.()
}

export function setLangOverride(lang: Lang | null): void {
  commit({ override: lang })
}

export function subscribeLang(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

export function langFromSearch(search: string): Lang | null {
  const v = new URLSearchParams(search).get('lang')
  if (!v) return null
  return /^en\b/i.test(v) ? 'en' : /^zh\b/i.test(v) ? 'zh-TW' : null
}

export function langFromStorageEvent(key: string | null, newValue: string | null): boolean {
  if (key !== null && key !== KEY) return false
  commit({ pref: parsePref(newValue) })
  return true
}

export function resetLangForTest(): void {
  state = null
  listeners.clear()
  inflight = null
  onLoadFailed = null
  failurePending = false
  failedInDoc = false
  onRetryByReload = null
}
