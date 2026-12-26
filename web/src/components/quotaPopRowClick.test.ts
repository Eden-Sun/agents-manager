import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const source = await readFile(new URL('./QuotaStrip.tsx', import.meta.url), 'utf8')
const popRow = source.match(/function PopRow\([\s\S]*?(?=\nfunction |\nexport )/)?.[0]

test('PopRow 不在列容器綁定點擊切換，空白處與 portal 點擊都不會切換已用盡', () => {
  assert.ok(popRow, 'QuotaStrip.tsx 要有 PopRow')
  const openTag = popRow.match(/<div\s+className=\{`quota-pop-row[\s\S]*?>/)?.[0]
  assert.ok(openTag, 'PopRow 要有 .quota-pop-row 容器')
  assert.doesNotMatch(openTag, /\bonClick=/, '標記已用盡只能點勾選框或其標籤，整列不綁 onClick')
})
