export function stripVersionHeading(body: string, version: string): string {
  const m = /^\s*#{1,6}[ \t]+([^\n]*)(?:\n|$)/.exec(body)
  if (!m) return body
  const bare = (v: string) => v.trim().replace(/^\[|\]$/g, '').replace(/^v(?=\d)/i, '')
  const title = m[1].trim()
  const want = bare(version)
  if (!want || !(bare(title) === want || bare(title.split(/\s+/)[0] ?? '') === want)) return body
  return body.slice(m[0].length).replace(/^\s*\n/, '')
}
