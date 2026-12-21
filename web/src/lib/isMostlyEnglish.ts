function isDelimiterRow(trimmedLine: string): boolean {
  if (!trimmedLine.includes('|')) return false
  let body = trimmedLine
  if (body.startsWith('|')) body = body.slice(1)
  if (body.endsWith('|')) body = body.slice(0, -1)
  if (body.trim() === '') return false
  return body.split('|').every((cell) => /^:?-+:?$/.test(cell.trim()))
}

function isTableLine(trimmedLine: string, inTableBlock: boolean): boolean {
  return inTableBlock || trimmedLine.startsWith('|')
}

function tableRowIndexes(lines: string[]): Set<number> {
  const rows = new Set<number>()
  for (let i = 0; i < lines.length;) {
    if (lines[i].trim() === '') {
      i++
      continue
    }
    let j = i
    let delim = -1
    while (j < lines.length && lines[j].trim() !== '') {
      if (delim < 0 && isDelimiterRow(lines[j].trim())) delim = j
      j++
    }
    const tableStart = delim < 0 ? -1 : delim > i ? delim - 1 : delim
    for (let k = i; k < j; k++) {
      if (isTableLine(lines[k].trim(), tableStart >= 0 && k >= tableStart)) rows.add(k)
    }
    i = j
  }
  return rows
}

function linesMostlyEnglish(lines: string[]): boolean {
  let englishDominantLineCount = 0
  let nonEmptyLineCount = 0
  let totalLatinCount = 0

  for (const line of lines) {
    const trimmedLine = line.trim()
    if (trimmedLine === '') continue

    const latin = (trimmedLine.match(/[A-Za-z]/g) ?? []).length
    const cjk = (trimmedLine.match(/[぀-ヿ㐀-鿿가-힯]/g) ?? []).length
    if (latin === 0 && cjk === 0) continue
    nonEmptyLineCount++

    if (latin > 4 * cjk) {
      englishDominantLineCount++
      totalLatinCount += latin
    }
  }

  if (nonEmptyLineCount === 0) return false
  return totalLatinCount > 20 && (englishDominantLineCount / nonEmptyLineCount) > 0.5
}

export function isMostlyEnglish(text: string): boolean {
  const prose = text
    .replace(/```[\s\S]*?(```|$)/g, ' ')
    .replace(/`[^`\n]*`/g, ' ')
    .replace(/https?:\/\/\S+/g, ' ')

  const lines = prose.split('\n')
  if (linesMostlyEnglish(lines)) return true
  const tableRows = tableRowIndexes(lines)
  return linesMostlyEnglish(lines.filter((_, i) => !tableRows.has(i)))
}
