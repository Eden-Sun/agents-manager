function isTableLine(trimmedLine: string): boolean {
  return trimmedLine.startsWith('|') || trimmedLine.includes(' | ')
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
  return linesMostlyEnglish(lines.filter((line) => !isTableLine(line.trim())))
}
