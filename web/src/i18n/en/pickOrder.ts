import type { Dict } from '../../lib/i18n/types'

const dict: Dict = {
  '規則的排序': 'Order of the pick rules',
  '由上到下比較，前面的條件先算。沒有加入 near_reset 時，快重置的帳號會直接當成「優先」；加入後只在它的位置比較。queue 加入後才會比較。': 'Compared top to bottom: earlier rules count first. Without near_reset listed, an account about to reset counts as first; once listed, it counts only at its own place. queue counts only when listed.',
  '先用標成優先的帳號，再一般，最後省著用': 'Accounts marked first, then normal, then sparing',
  '先挑閒置的，再未啟動，最後忙碌的': 'Idle first, then stopped, then busy',
  '距離重置每小時剩最多額度的優先': 'Most quota left per hour until reset first',
  '這個帳號偏好的模型優先': "The account's preferred model first",
  '快重置而且還有額度的帳號優先': 'Accounts about to reset with quota left first',
  '排隊較少的優先': 'Shorter queue first',
  '上移': 'Up',
  '下移': 'Down',
  '移除': 'Remove',
  '加入排序項目': 'Add to the order',
  '選一項加入…': 'Choose one to add…',
  '回到預設': 'Back to default',
  '儲存中…': 'Saving…',
  '排序：{order}': 'Order: {order}',
  '用一句話描述順序': 'Describe the order in one sentence',
  '快重置的先用，再挑閒置的': 'Use accounts about to reset first, then idle ones',
  '轉成順序': 'Turn into an order',
  '轉換中…': 'Converting…',
  '文字轉順序目前沒有開（Claude API 的「挑人規則轉換」用途）。清單仍可直接調整。': 'Text-to-order conversion is off (the "Rule text conversion" use under Claude API). The list can still be adjusted directly.',
  '伺服器還不能用一句話轉換順序（需要更新）。': 'This server cannot turn a sentence into an order yet (it needs an update).',
  '這句話對不上任何已知的順序條件，請換個說法或直接調整清單': 'This sentence does not match any known order criterion. Try other words or adjust the list directly.',
  '轉換失敗（{error}），清單沒有變。': 'Conversion failed ({error}); the list is unchanged.',
  '看不懂的部分': "Parts I can't read",
  '建議的順序': 'Proposed order',
  '套用': 'Apply',
  '取消': 'Cancel',
}

export default dict
