import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, typeInto, unmountAll, until } from '../testing/domHarness'
import { shortTimeZoneList } from '../testing/shortTimeZoneList'
import { useStore } from '../store/store'
import { MockServerSchedules } from '../api/mockServerSchedules'
import { ApiError } from '../api/types'
import { ScheduleEditor } from './ScheduleEditor'
import { ProjectSchedules } from './ProjectSchedules'
import { cadenceText, scheduleRowLines } from './format'
import { describeHolidayEffect, normalizeHolidaysForMode, todayDateInTz } from './holidays'

afterEach(unmountAll)
let tzList: ReturnType<typeof shortTimeZoneList>
before(async () => {
  await setupDom()
  tzList = shortTimeZoneList()
})
after(async () => {
  tzList.restore()
  await teardownDom()
})
beforeEach(() => {
  useStore.setState({
    projects: [{ id: 'p1', label: '專案', path: '/project', host: 'local' }],
    bots: [{ id: 'b1', name: '排程 Bot', project_id: 'p1', kind: 'claude', role: 'scheduler', model: null, effort: null, managed_by: 'user', parent_bot_id: null, share_profile: null }],
    runs: {}, notices: [], schedulesRev: 0,
  } as never)
})

const todayTaipei = todayDateInTz('Asia/Taipei')

function holidayCalendar(days: { date: string; name: string }[], covered_until = '2027-12-31') {
  return { covered_until, days }
}

function selectValue(el: HTMLSelectElement, value: string) {
  return act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!.call(el, value)
    el.dispatchEvent(new Event('change', { bubbles: true }))
  })
}

const findSelectByOption = (root: ParentNode, value: string) =>
  [...root.querySelectorAll<HTMLSelectElement>('select')].find((s) => [...s.options].some((o) => o.value === value))!

const findButton = (root: ParentNode, text: string) =>
  [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === text)!

test('describeHolidayEffect: 今天是國定假日／下一個國定假日／涵蓋天數低於 60 天提醒', () => {
  const now = new Date('2026-12-25T04:00:00Z')
  const cal = holidayCalendar([
    { date: '2026-12-25', name: '行憲紀念日' },
    { date: '2027-01-01', name: '中華民國開國紀念日' },
  ], '2027-12-31')
  const skipToday = describeHolidayEffect('skip', cal, 'Asia/Taipei', now)
  assert.equal(skipToday.status, '今天是行憲紀念日，不會執行')
  assert.match(skipToday.note, /補假/)
  assert.equal(skipToday.coverageWarning, null)

  const onlyToday = describeHolidayEffect('only', cal, 'Asia/Taipei', now)
  assert.equal(onlyToday.status, '今天是行憲紀念日，會執行')

  const normalToday = describeHolidayEffect('', cal, 'Asia/Taipei', now)
  assert.equal(normalToday.status, '今天是行憲紀念日，仍會照常執行')

  const nextDay = new Date('2026-12-26T04:00:00Z')
  const skipNext = describeHolidayEffect('skip', cal, 'Asia/Taipei', nextDay)
  assert.equal(skipNext.status, '下一個國定假日是 2027-01-01 中華民國開國紀念日，當天不會執行')

  const shortCal = holidayCalendar([{ date: '2026-12-25', name: '行憲紀念日' }], '2027-01-31')
  const warned = describeHolidayEffect('skip', shortCal, 'Asia/Taipei', now)
  assert.match(warned.coverageWarning ?? '', /2027-01-31/)
  assert.match(warned.coverageWarning ?? '', /農曆假日/)
})

test('describeHolidayEffect: weekly 與週一至週五只看有勾選星期的假日，沒選星期不顯示狀態行', () => {
  const fridayHoliday = new Date('2026-12-25T04:00:00Z')
  const cal = holidayCalendar([
    { date: '2026-12-25', name: '行憲紀念日' },
    { date: '2027-01-01', name: '中華民國開國紀念日' },
    { date: '2027-02-06', name: '春節（週六）' },
    { date: '2027-02-07', name: '春節（週日）' },
    { date: '2027-02-08', name: '春節（週一）' },
  ])

  const monOnly = describeHolidayEffect('', cal, 'Asia/Taipei', fridayHoliday, 'weekly', [0])
  assert.equal(monOnly.status, '下一個國定假日是 2027-02-08 春節（週一），當天仍會照常執行')

  const noDays = describeHolidayEffect('skip', cal, 'Asia/Taipei', fridayHoliday, 'weekly', [])
  assert.equal(noDays.status, null)

  const friBeforeWeekendHoliday = new Date('2027-02-05T04:00:00Z')
  const weekdaysSkip = describeHolidayEffect('skip', cal, 'Asia/Taipei', friBeforeWeekendHoliday, 'weekdays')
  assert.equal(weekdaysSkip.status, '下一個國定假日是 2027-02-08 春節（週一），當天不會執行')
})

test('編輯器切換每週星期勾選時，假日影響說明即時更新', async () => {
  const row = {
    id: 's1', project_id: 'p1', bot_id: 'b1', name: '週報', prompt: '摘要', mode: 'weekly', tz: 'Asia/Taipei',
    spec: { mode: 'weekly', time: '09:00', weekdays: [0], holidays: 'skip' }, next_due: '2027-01-04T01:00:00Z',
    enabled: true, generation: 1, notify: 'failure', clear_after: false, created_at: '', updated_at: '', open: null, recent: [],
  }
  const todayWd = (new Date(`${todayTaipei}T00:00:00Z`).getUTCDay() + 6) % 7
  const otherWd = (todayWd + 1) % 7
  const weekdayNames = ['週一', '週二', '週三', '週四', '週五', '週六', '週日']
  row.spec.weekdays = [otherWd]
  fakeApi((req) => {
    if (req.method === 'GET' && req.path.endsWith('/schedules/holidays')) {
      return holidayCalendar([{ date: todayTaipei, name: '行憲紀念日' }])
    }
    if (req.method === 'GET' && req.path.endsWith('/schedules/s1')) return row
    return { schedules: [] }
  })

  await mount(<ScheduleEditor projectId="p1" scheduleId="s1" onClose={() => {}} onSelect={() => {}} />)
  await settle()

  const root = document.body
  assert.equal(root.querySelector('.schedule-holidays-status'), null, '今日不是勾選的星期，不該顯示今日假日')

  const checkFor = (wd: number) =>
    [...root.querySelectorAll<HTMLLabelElement>('label.inline-check')].find((l) => l.textContent?.trim() === weekdayNames[wd])!.querySelector<HTMLInputElement>('input')!

  await click(checkFor(todayWd))
  assert.equal(root.querySelector('.schedule-holidays-status')?.textContent, '今天是行憲紀念日，不會執行')

  await click(checkFor(todayWd))
  await click(checkFor(otherWd))
  assert.equal(root.querySelector('.schedule-holidays-status'), null, '沒有勾選任何星期時不顯示狀態行')
})

test('normalizeHolidaysForMode: weekly 不允許 only，once/interval 清空', () => {
  assert.equal(normalizeHolidaysForMode('daily', 'only'), 'only')
  assert.equal(normalizeHolidaysForMode('daily', 'skip'), 'skip')
  assert.equal(normalizeHolidaysForMode('weekdays', 'skip'), 'skip')
  assert.equal(normalizeHolidaysForMode('weekdays', 'only'), '')
  assert.equal(normalizeHolidaysForMode('weekly', 'only'), '')
  assert.equal(normalizeHolidaysForMode('once', 'skip'), '')
  assert.equal(normalizeHolidaysForMode('interval', 'skip'), '')
})

test('編輯器選項、今日假日說明、切模式重設與送出／關閉 PATCH', async () => {
  const row = {
    id: 's1', project_id: 'p1', bot_id: 'b1', name: '早報', prompt: '摘要', mode: 'daily', tz: 'Asia/Taipei',
    spec: { mode: 'daily', time: '09:00', holidays: 'only' }, next_due: '2026-12-25T01:00:00Z',
    enabled: true, generation: 1, notify: 'failure', clear_after: false, created_at: '', updated_at: '', open: null, recent: [],
  }
  const requests = fakeApi((req) => {
    if (req.method === 'GET' && req.path.endsWith('/schedules/holidays')) {
      return holidayCalendar([{ date: todayTaipei, name: '行憲紀念日' }], todayTaipei)
    }
    if (req.method === 'GET' && req.path.endsWith('/schedules/s1')) return row
    if (req.method === 'PATCH') return { ...row, ...(req.body as object) }
    return { schedules: [] }
  })

  await mount(<ScheduleEditor projectId="p1" scheduleId="s1" onClose={() => {}} onSelect={() => {}} />)
  await settle()

  const root = document.body
  const holidaySelect = findSelectByOption(root, 'skip')
  assert.equal(holidaySelect.value, 'only')
  assert.deepEqual([...holidaySelect.options].map((o) => o.value), ['', 'skip', 'only'])
  assert.match(root.textContent ?? '', /今天是行憲紀念日，會執行/)
  assert.match(root.textContent ?? '', /補假/)
  assert.match(root.textContent ?? '', /農曆假日/)

  const modeSelect = findSelectByOption(root, 'weekdays')
  await selectValue(modeSelect, 'weekdays')
  assert.equal(findSelectByOption(root, 'skip').value, '')
  assert.deepEqual([...findSelectByOption(root, 'skip').options].map((o) => o.value), ['', 'skip'])
  assert.match(root.textContent ?? '', /已重設為「照常執行」/)

  await selectValue(findSelectByOption(root, 'skip'), 'skip')
  const todayIsWeekend = [0, 6].includes(new Date(`${todayTaipei}T00:00:00Z`).getUTCDay())
  if (todayIsWeekend) assert.equal(root.querySelector('.schedule-holidays-status'), null)
  else assert.match(root.textContent ?? '', /今天是行憲紀念日，不會執行/)

  await selectValue(modeSelect, 'once')
  assert.equal(document.querySelector('.schedule-holidays'), null)
  await selectValue(modeSelect, 'daily')
  assert.equal(findSelectByOption(root, 'skip').value, '', '切去 once 再切回 daily 應維持重設後的照常執行')

  await click(findButton(root, '儲存'))
  await settle()
  const patch = requests.find((r) => r.method === 'PATCH')!
  assert.deepEqual((patch.body as Record<string, unknown>).spec, { mode: 'daily', time: '09:00' })
})

test('列表列在啟用與停用狀態都顯示國定假日設定，複製排程保留 holidays', async () => {
  const skipRow = {
    id: 's1', code: 'S1', project_id: 'p1', bot_id: 'b1', name: '平日打卡', prompt: '打卡',
    mode: 'weekly' as const, tz: 'Asia/Taipei',
    spec: { mode: 'weekly', time: '09:00', weekdays: [0, 1, 2, 3, 4], holidays: 'skip' },
    next_due: '2026-12-28T01:00:00Z', enabled: true, generation: 1, notify: 'failure' as const,
    clear_after: false, from_base: false, created_at: '', updated_at: '', open: null, last: null, recent: [],
  }
  const onlyOff = {
    ...skipRow, id: 's2', code: 'S2', name: '假日提醒', mode: 'daily' as const,
    spec: { mode: 'daily', time: '10:00', holidays: 'only' }, enabled: false, next_due: null,
  }
  assert.equal(cadenceText(skipRow as never), '每週一、二、三、四、五 09:00 · 國定假日不執行')
  assert.equal(cadenceText(onlyOff as never), '每天 10:00 · 只在國定假日執行')
  const line = scheduleRowLines(skipRow as never, undefined, new Date('2026-12-25T02:00:00Z').getTime())
  assert.match(line.next.text, /國定假日不執行/)

  const requests = fakeApi((req) => {
    if (req.method === 'GET' && req.path.endsWith('/schedules/holidays')) return holidayCalendar([])
    if (req.method === 'GET' && req.path.endsWith('/projects/p1/schedules')) return { schedules: [skipRow, onlyOff] }
    if (req.method === 'GET' && req.path.endsWith('/schedules/s1')) return skipRow
    if (req.method === 'POST') return { ...skipRow, ...(req.body as object), id: 'copy1' }
    return undefined
  })

  await mount(<ProjectSchedules projectId="p1" onOpen={() => {}} />)
  await settle()
  const items = [...document.querySelectorAll<HTMLElement>('.project-schedule-item')]
  assert.match(items[0].textContent ?? '', /國定假日不執行/)
  assert.match(items[1].textContent ?? '', /只在國定假日執行/)

  await click(items[0].querySelector<HTMLButtonElement>('[aria-haspopup="menu"]')!)
  const copyBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.trim() === '複製排程…')!
  await click(copyBtn)
  await until(() => document.querySelector('[role="dialog"]') !== null, 'copy dialog')
  await settle()

  const dlg = document.querySelector<HTMLElement>('[role="dialog"]')!
  assert.equal(findSelectByOption(dlg, 'skip').value, 'skip')
  await typeInto(dlg.querySelector<HTMLInputElement>('input')!, '平日打卡副本')
  await click(findButton(dlg, '建立排程'))
  await settle()

  const post = requests.find((r) => r.method === 'POST')!
  assert.deepEqual((post.body as Record<string, unknown>).spec, {
    mode: 'weekly', time: '09:00', weekdays: [0, 1, 2, 3, 4], holidays: 'skip',
  })
})

test('MockServerSchedules 驗證 holidays 規則並提供 /schedules/holidays', () => {
  const srv = new MockServerSchedules(() => true)
  const cal = srv.handle('GET', '/schedules/holidays', {}, () => {}) as { covered_until: string; days: { date: string; name: string }[] }
  assert.equal(cal.covered_until, '2027-12-31')
  assert.ok(cal.days.some((d) => d.date === '2026-12-25' && d.name === '行憲紀念日'))

  const post = (spec: Record<string, unknown>, crid: string) =>
    srv.handle('POST', '/projects/p1/schedules', { client_request_id: crid, name: 'n', prompt: 'p', bot_id: 'b1', tz: 'Asia/Taipei', spec }, () => {})

  assert.throws(() => post({ mode: 'weekly', time: '09:00', weekdays: [0], holidays: 'only' }, 'c1'), ApiError)
  assert.throws(() => post({ mode: 'once', at: '2027-01-01T09:00', holidays: 'skip' }, 'c2'), ApiError)
  assert.throws(() => post({ mode: 'interval', every_secs: 3600, holidays: 'skip' }, 'c3'), ApiError)
  assert.throws(() => post({ mode: 'daily', time: '09:00', holidays: 'bogus' }, 'c4'), ApiError)
  const ok = post({ mode: 'daily', time: '09:00', holidays: 'only' }, 'c5') as { spec: Record<string, unknown> }
  assert.equal(ok.spec.holidays, 'only')
})
