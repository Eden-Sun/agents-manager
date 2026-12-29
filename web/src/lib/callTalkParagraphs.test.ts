import test from 'node:test'
import assert from 'node:assert/strict'
import { callTalkParagraphs } from './callTalkParagraphs.ts'

test('空字串不產生段落，短的一句維持原樣', () => {
  assert.deepEqual(callTalkParagraphs(''), [])
  assert.deepEqual(callTalkParagraphs('Hi, can you hear me?'), ['Hi, can you hear me?'])
  assert.deepEqual(callTalkParagraphs('聽得到，請說。'), ['聽得到，請說。'])
})

test('超過 60 字的中文每兩句一段，以句號問號驚嘆號切', () => {
  const text = '我先看測試紀錄。你記得是在手機版還是電腦版失敗嗎？好，我先看一下原因。等待時間太短，頁面還沒載入完就按了按鈕！我把它改成等按鈕出現再按。改完會跑十次確認。'
  assert.deepEqual(callTalkParagraphs(text), [
    '我先看測試紀錄。你記得是在手機版還是電腦版失敗嗎？',
    '好，我先看一下原因。等待時間太短，頁面還沒載入完就按了按鈕！',
    '我把它改成等按鈕出現再按。改完會跑十次確認。',
  ])
})

test('超過 60 字的英文在句末標點後的空白處切段', () => {
  const text = 'Found it. The wait is too short, so the button is pressed before the page has loaded. I will wait for the button instead, then run the test ten times.'
  assert.deepEqual(callTalkParagraphs(text), [
    'Found it. The wait is too short, so the button is pressed before the page has loaded.',
    'I will wait for the button instead, then run the test ten times.',
  ])
  assert.deepEqual(callTalkParagraphs('Done! Are you sure? Yes, ship it now please, the tests are green and the build is clean.'), [
    'Done! Are you sure?',
    'Yes, ship it now please, the tests are green and the build is clean.',
  ])
})

test('切段不丟字，合回去與原文相同', () => {
  const en = 'Found it. The wait is too short, so the button is pressed before the page has loaded. I will wait for the button instead, then run the test ten times.'
  const zh = '我先看測試紀錄。你記得是在手機版還是電腦版失敗嗎？好，我先看一下原因。等待時間太短，頁面還沒載入完就按了按鈕！我把它改成等按鈕出現再按。改完會跑十次確認。'
  const dot = 'Version 3.14 is out and the build of agm.daemon finished without errors so we can ship it today now.'
  assert.equal(callTalkParagraphs(en).join(' '), en)
  assert.equal(callTalkParagraphs(zh).join(''), zh)
  assert.equal(callTalkParagraphs(dot).join(' '), dot)
})

test('小數點與句點後沒有空白的情況不切', () => {
  const text = 'Version 3.14 is out and the build of agm.daemon finished without errors so we can ship it today now.'
  assert.deepEqual(callTalkParagraphs(text), [text])
})

test('超過 60 字但沒有任何標點，整段保留為一段', () => {
  const text = 'word '.repeat(20).trim()
  assert.deepEqual(callTalkParagraphs(text), [text])
})
