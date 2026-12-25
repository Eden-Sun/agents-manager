
const TAIL_LINES = 16
const RM_WARNING =
  /^(dangerous (rm|rmdir) operation|claude code can't be sure|checking this command took too long, and it may remove files|this command could not be (fully )?checked for dangerous rm operations|this shell -c script runs rm and could not be checked|this command passes a shell -c script that runs rm)/

function normLine(line: string): string {
  const spaced = Array.from(line)
    .map((c) => (/\s/.test(c) || '│┌┐└┘─├┤┬┴┼╭╮╯╰▎▔'.includes(c) ? ' ' : c.toLowerCase()))
    .join('')
  return spaced.split(/\s+/).filter(Boolean).join(' ').replace(/^[❯›»>*●•⏺⎿✻\-—\s]+/, '').trim()
}

export function isDangerousRmScreen(text: string | null | undefined): boolean {
  if (!text) return false
  const lines = text.split('\n').filter((l) => l.trim() !== '')
  const tail = lines.slice(Math.max(0, lines.length - TAIL_LINES)).map(normLine)
  const question = tail.map((l) => l.startsWith('do you want to proceed')).lastIndexOf(true)
  if (question < 0) return false
  const after = tail.slice(question + 1)
  if (!after.some((l) => l.startsWith('1. yes')) || !after.some((l) => l.startsWith('2. no'))) return false
  const above = tail.slice(0, question)
  return above.some((_, i) => RM_WARNING.test(above.slice(i).join(' ')))
}
