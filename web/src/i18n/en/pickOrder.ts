import type { Dict } from '../../lib/i18n/types'

const dict: Dict = {
  '規則的排序': 'Order of the pick rules',
  '由上到下比較，前面的條件先算；不列的前四項照預設順序接在後面，near_reset 與 queue 只有在這裡加入才會生效。': 'Compared top to bottom: earlier rules count first. Any of the first four not listed follow in default order; near_reset and queue only count when they are listed here.',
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
}

export default dict
