export function isStandalone(win: { matchMedia?: (query: string) => { matches: boolean }; navigator?: Navigator } = typeof window !== 'undefined' ? window : {}): boolean {
  const nav = (win.navigator ?? (typeof navigator !== 'undefined' ? navigator : undefined)) as (Navigator & { standalone?: boolean }) | undefined
  return nav?.standalone === true || win.matchMedia?.('(display-mode: standalone)').matches === true
}

export function pageTitle(o: { base: string; total: number; screen: string; standalone: boolean }): string {
  const scoped = o.screen && !o.standalone ? `${o.screen} · ${o.base}` : o.base
  return o.total > 0 ? `(${o.total > 99 ? '99+' : o.total}) ${scoped}` : scoped
}
