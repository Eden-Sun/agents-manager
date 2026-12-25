import type { ScheduleHolidays, ScheduleHolidaysCalendar, ScheduleMode } from '../api/schedules'
import { t } from '../lib/i18n'

export type ScheduleFormMode = ScheduleMode | 'weekdays'
export type HolidayChoice = '' | ScheduleHolidays

export function holidaysAllowed(mode: ScheduleFormMode): boolean {
  return mode === 'daily' || mode === 'weekdays' || mode === 'weekly'
}

export function holidaysOnlyAllowed(mode: ScheduleFormMode): boolean {
  return mode === 'daily'
}

export function parseHolidays(raw: unknown): HolidayChoice {
  return raw === 'skip' || raw === 'only' ? raw : ''
}

export function normalizeHolidaysForMode(mode: ScheduleFormMode, holidays: HolidayChoice): HolidayChoice {
  if (!holidaysAllowed(mode)) return ''
  if (holidays === 'only' && !holidaysOnlyAllowed(mode)) return ''
  return holidays
}

export function holidaysLabel(raw: unknown): string {
  if (raw === 'skip') return t('國定假日不執行')
  if (raw === 'only') return t('只在國定假日執行')
  return ''
}

function safeZone(tz: string): string {
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: tz })
    return tz
  } catch {
    return 'UTC'
  }
}

export function todayDateInTz(tz: string, now: Date = new Date()): string {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: safeZone(tz),
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(now)
  const v = (type: string) => parts.find((p) => p.type === type)?.value ?? ''
  return `${v('year')}-${v('month')}-${v('day')}`
}

function parseDateDays(isoDate: string): number | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(isoDate)
  if (!m) return null
  return Math.round(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])) / 86_400_000)
}

function mondayIndexOfDate(isoDate: string): number | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(isoDate)
  if (!m) return null
  const d = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])))
  return (d.getUTCDay() + 6) % 7
}

function activeWeekdaysFor(mode: ScheduleFormMode, weekdays?: readonly number[]): Set<number> | null {
  if (mode === 'daily') return null
  if (mode === 'weekdays') return new Set([0, 1, 2, 3, 4])
  if (mode === 'weekly') return new Set(weekdays ?? [])
  return new Set()
}

export interface HolidayEffectInfo {
  status: string | null
  note: string
  coverageWarning: string | null
}

export function describeHolidayEffect(
  holidays: HolidayChoice,
  calendar: ScheduleHolidaysCalendar | null,
  tz: string,
  now: Date = new Date(),
  mode: ScheduleFormMode = 'daily',
  weekdays?: readonly number[],
): HolidayEffectInfo {
  const note = t('含補假，不含一般週末，依排程時區日期判斷。')
  if (!calendar) return { status: null, note, coverageWarning: null }
  const today = todayDateInTz(tz, now)
  const activeDays = activeWeekdaysFor(mode, weekdays)
  const matchesWeekday = (isoDate: string): boolean => {
    if (activeDays === null) return true
    if (activeDays.size === 0) return false
    const wd = mondayIndexOfDate(isoDate)
    return wd !== null && activeDays.has(wd)
  }
  const todayHit = matchesWeekday(today) ? (calendar.days.find((d) => d.date === today) ?? null) : null
  const nextHit = todayHit ? null : (calendar.days.find((d) => d.date > today && matchesWeekday(d.date)) ?? null)

  let status: string | null = null
  if (todayHit) {
    if (holidays === 'skip') status = t('今天是{name}，不會執行', { name: todayHit.name })
    else if (holidays === 'only') status = t('今天是{name}，會執行', { name: todayHit.name })
    else status = t('今天是{name}，仍會照常執行', { name: todayHit.name })
  } else if (nextHit) {
    if (holidays === 'skip') status = t('下一個國定假日是 {date} {name}，當天不會執行', { date: nextHit.date, name: nextHit.name })
    else if (holidays === 'only') status = t('下一個國定假日是 {date} {name}，當天會執行', { date: nextHit.date, name: nextHit.name })
    else status = t('下一個國定假日是 {date} {name}，當天仍會照常執行', { date: nextHit.date, name: nextHit.name })
  }

  let coverageWarning: string | null = null
  const todayDays = parseDateDays(today)
  const untilDays = parseDateDays(calendar.covered_until)
  if (todayDays !== null && untilDays !== null && untilDays - todayDays < 60) {
    coverageWarning = t('日曆表涵蓋至 {date}，之後的農曆假日尚未公布，僅能辨識固定日期假日。', { date: calendar.covered_until })
  }

  return { status, note, coverageWarning }
}
