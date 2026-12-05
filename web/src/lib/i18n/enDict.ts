import type { Dict } from './types'

type Loader = () => Promise<{ EN: Dict }>

const EMPTY: Dict = {}
let dict: Dict | null = null
let pending: Promise<Dict> | null = null
let loader: Loader = () => import('../../i18n/en')

export function enDict(): Dict | null {
  return dict
}

export function enDictOrEmpty(): Dict {
  return dict ?? EMPTY
}

export function loadEnDict(): Promise<Dict> {
  if (dict) return Promise.resolve(dict)
  pending ??= loader().then(
    (m) => {
      dict = m.EN
      return m.EN
    },
    (e: unknown) => {
      pending = null
      throw e
    },
  )
  return pending
}

export function seedEnDict(d: Dict): void {
  dict = d
}

export function setEnLoaderForTest(fn: Loader | null): void {
  loader = fn ?? (() => import('../../i18n/en'))
  dict = null
  pending = null
}
