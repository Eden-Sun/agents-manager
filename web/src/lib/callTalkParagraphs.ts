const LONG_TURN = 60
const SENTENCES_PER_PARAGRAPH = 2
const SENTENCE = /.*?(?:[。！？]+|[.!?]+(?=\s|$))\s*|.+$/gs

export function callTalkParagraphs(text: string): string[] {
  if (text === '') return []
  if (text.length <= LONG_TURN) return [text]
  const sentences = text.match(SENTENCE) ?? [text]
  const paragraphs: string[] = []
  for (let i = 0; i < sentences.length; i += SENTENCES_PER_PARAGRAPH) {
    paragraphs.push(sentences.slice(i, i + SENTENCES_PER_PARAGRAPH).join('').trimEnd())
  }
  return paragraphs
}
