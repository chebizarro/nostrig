/**
 * Civil dates, computed rather than borrowed.
 *
 * A recurrence series is a property of the schedule alone, so the calendar it is
 * enumerated on must not depend on the reader's clock, the reader's zone, or
 * `Date`'s two-digit-year rule -- `Date.UTC(26, 0, 1)` means 1926, and a
 * template that named the year 0026 would silently produce a different series in
 * the browser than it does in Go. These are the standard integer algorithms over
 * days since 1970-01-01, which have neither problem.
 */

import { goQuote } from './go'

export interface CivilDate {
  readonly year: number
  readonly month: number
  readonly day: number
}

export function isLeapYear(year: number): boolean {
  return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0
}

const MONTH_LENGTHS: readonly number[] = [31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]

export function daysInMonth(year: number, month: number): number {
  if (month === 2) {
    return isLeapYear(year) ? 29 : 28
  }
  return MONTH_LENGTHS[month - 1] as number
}

/** Days since 1970-01-01, for a proleptic Gregorian civil date. */
export function daysFromCivil(year: number, month: number, day: number): number {
  const shifted = month <= 2 ? year - 1 : year
  const era = Math.floor(shifted / 400)
  const yearOfEra = shifted - era * 400
  const dayOfYear = Math.floor((153 * (month + (month > 2 ? -3 : 9)) + 2) / 5) + day - 1
  const dayOfEra = yearOfEra * 365 + Math.floor(yearOfEra / 4) - Math.floor(yearOfEra / 100) + dayOfYear
  return era * 146097 + dayOfEra - 719468
}

export function civilFromDays(days: number): CivilDate {
  const shifted = days + 719468
  const era = Math.floor(shifted / 146097)
  const dayOfEra = shifted - era * 146097
  const yearOfEra = Math.floor(
    (dayOfEra - Math.floor(dayOfEra / 1460) + Math.floor(dayOfEra / 36524) - Math.floor(dayOfEra / 146096)) / 365,
  )
  const year = yearOfEra + era * 400
  const dayOfYear = dayOfEra - (365 * yearOfEra + Math.floor(yearOfEra / 4) - Math.floor(yearOfEra / 100))
  const monthPrime = Math.floor((5 * dayOfYear + 2) / 153)
  const day = dayOfYear - Math.floor((153 * monthPrime + 2) / 5) + 1
  const month = monthPrime + (monthPrime < 10 ? 3 : -9)
  return { year: month <= 2 ? year + 1 : year, month, day }
}

/** ISO weekday, 1 = Monday .. 7 = Sunday. Day 0 (1970-01-01) was a Thursday. */
export function isoWeekday(days: number): number {
  return ((((days + 3) % 7) + 7) % 7) + 1
}

export function pad2(value: number): string {
  return value.toString().padStart(2, '0')
}

export function pad4(value: number): string {
  return value.toString().padStart(4, '0')
}

export function formatCivilDate(date: CivilDate): string {
  return `${pad4(date.year)}-${pad2(date.month)}-${pad2(date.day)}`
}

/**
 * `parseTemplateDate`: a strict calendar date.
 *
 * The round trip is what makes it strict. Go accepts a one-digit month for a
 * two-digit layout, so `2026-9-1` and `2026-09-01` would otherwise be two
 * encodings of one day -- and two digests of one template.
 */
export function parseTemplateDate(value: string): CivilDate {
  const match = /^(\d{4})-(\d{1,2})-(\d{1,2})$/.exec(value)
  if (match === null) {
    throw new Error('date must be a strict YYYY-MM-DD calendar date')
  }
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  if (month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month)) {
    throw new Error('date must be a strict YYYY-MM-DD calendar date')
  }
  const date = { year, month, day }
  if (formatCivilDate(date) !== value) {
    throw new Error(`date ${goQuote(value)} is not canonically formatted`)
  }
  return date
}

export function isTemplateDate(value: string): boolean {
  try {
    parseTemplateDate(value)
    return true
  } catch {
    return false
  }
}

/** `time.Time.AddDate(0, months, 0)` applied to the first of a month. */
export function addMonthsToFirst(date: CivilDate, months: number): CivilDate {
  const total = date.year * 12 + (date.month - 1) + months
  return { year: Math.floor(total / 12), month: (((total % 12) + 12) % 12) + 1, day: 1 }
}
