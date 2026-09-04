import { sha256HexOfString } from '../wire/digest'
import {
  addMonthsToFirst,
  civilFromDays,
  daysFromCivil,
  daysInMonth,
  formatCivilDate,
  isoWeekday,
  pad2,
  parseTemplateDate,
  type CivilDate,
} from './civil'
import { goByteLength, goQuote, goTrimSpace, parseCanonicalInt64 } from './go'
import { isLowerHexId, isTemplateCoordinate, messageOf } from './identity'
import {
  MAX_RECURRENCE_COUNT,
  MAX_RECURRENCE_DAILY_INTERVAL,
  MAX_RECURRENCE_HORIZON_YEARS,
  MAX_RECURRENCE_MONTHLY_INTERVAL,
  MAX_RECURRENCE_RULE_BYTES,
  MAX_RECURRENCE_SERIES_LENGTH,
  MAX_RECURRENCE_WEEKLY_INTERVAL,
  RECURRENCE_DAILY,
  RECURRENCE_EVALUATOR_REVISION_V1,
  RECURRENCE_MISSED_CATCH_UP,
  RECURRENCE_MISSED_LATEST_ONLY,
  RECURRENCE_MONTHLY,
  RECURRENCE_OCCURRENCE_FRAMING_V1,
  RECURRENCE_TASK_ID_PREFIX_V1,
  RECURRENCE_WEEKLY,
  type RecurrenceScheduleV1,
} from './types'

/**
 * The recurrence contract: a bounded calendar vocabulary, not a scheduler.
 *
 * Three frequencies, an interval, a start date, a local time, an IANA zone, an
 * optional weekday set, exactly one termination bound, and one missed-run
 * policy. RRULE's full grammar has well-known implementation divergences, and a
 * rule two honest clients answer differently is not a rule, it is a race -- which
 * is precisely the failure this port would introduce if it approximated instead
 * of refusing.
 */

const FREQUENCY_INTERVAL_LIMITS: Readonly<Record<string, number>> = {
  [RECURRENCE_DAILY]: MAX_RECURRENCE_DAILY_INTERVAL,
  [RECURRENCE_WEEKLY]: MAX_RECURRENCE_WEEKLY_INTERVAL,
  [RECURRENCE_MONTHLY]: MAX_RECURRENCE_MONTHLY_INTERVAL,
}

export function isRecurrenceFrequency(value: string): boolean {
  return Object.prototype.hasOwnProperty.call(FREQUENCY_INTERVAL_LIMITS, value)
}

export function isRecurrenceMissed(value: string): boolean {
  return value === RECURRENCE_MISSED_CATCH_UP || value === RECURRENCE_MISSED_LATEST_ONLY
}

function parseRecurrenceLocalTime(value: string): number {
  if (value.length !== 5 || value[2] !== ':') {
    throw new Error('local_time must be HH:MM')
  }
  const hours = parseTwoDigits(value.slice(0, 2))
  const minutes = parseTwoDigits(value.slice(3, 5))
  if (hours === undefined || minutes === undefined || hours > 23 || minutes > 59) {
    throw new Error('local_time must be a 24-hour HH:MM time')
  }
  return hours * 60 + minutes
}

function parseTwoDigits(value: string): number | undefined {
  return /^\d{2}$/.test(value) ? Number(value) : undefined
}

/**
 * Resolves and canonically names an IANA zone.
 *
 * `Local` is refused because it names the reader's machine rather than a place:
 * the same signed schedule would fire at a different instant for every reader,
 * which is the one thing a shared calendar may not do.
 *
 * The canonical-name check deserves a note, because the two toolchains differ in
 * how they get here. Go looks the name up in the embedded tzdata by exact
 * spelling, so `america/new_york` is simply not found; ICU resolves names
 * case-insensitively and canonicalizes links. Refusing a name that differs from
 * ICU's canonical form *only in case* reproduces Go's refusal, while a genuine
 * alias -- `US/Eastern`, which Go finds in tzdata and keeps under the name it was
 * given -- is accepted by both.
 */
export function recurrenceLocation(name: string): string {
  if (name === '') {
    throw new Error('time_zone is required')
  }
  if (name !== goTrimSpace(name)) {
    throw new Error('time_zone must not carry surrounding whitespace')
  }
  if (name === 'Local') {
    throw new Error("time_zone must name an IANA zone, not the reader's local zone")
  }
  let resolved: string
  try {
    resolved = new Intl.DateTimeFormat('en-US', { timeZone: name }).resolvedOptions().timeZone
  } catch {
    throw new Error(`time_zone ${goQuote(name)} is not a known IANA zone`)
  }
  if (resolved !== name && resolved.toLowerCase() === name.toLowerCase()) {
    throw new Error(`time_zone ${goQuote(name)} is not canonically named`)
  }
  return name
}

const formatters = new Map<string, Intl.DateTimeFormat>()

function zoneFormatter(timeZone: string): Intl.DateTimeFormat {
  const cached = formatters.get(timeZone)
  if (cached !== undefined) {
    return cached
  }
  const formatter = new Intl.DateTimeFormat('en-US', {
    timeZone,
    hourCycle: 'h23',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    era: 'short',
  })
  formatters.set(timeZone, formatter)
  return formatter
}

interface ZoneReading {
  /** The wall clock in the zone, `YYYY-MM-DDTHH:MM`. */
  readonly wall: string
  /** Seconds the wall clock is ahead of UTC at that instant. */
  readonly offset: number
}

/**
 * What a zone's wall clock reads at one exact instant.
 *
 * This is the only place the port consults a zone database, and it consults it
 * with an instant the caller supplied. Nothing here reads the ambient clock or
 * the host's local zone: a plan computed on a laptop in Lisbon and the same plan
 * computed by the coordinator are the same plan, or the corpus fails.
 */
function readZone(timeZone: string, epochSeconds: number): ZoneReading {
  const parts = zoneFormatter(timeZone).formatToParts(new Date(epochSeconds * 1000))
  const field = (type: Intl.DateTimeFormatPartTypes): string => {
    const found = parts.find((part) => part.type === type)
    if (found === undefined) {
      throw new Error(`time_zone ${goQuote(timeZone)} produced no ${type} field`)
    }
    return found.value
  }
  const era = parts.find((part) => part.type === 'era')?.value ?? 'AD'
  const numericYear = Number(field('year'))
  const year = era === 'BC' || era === 'B' ? 1 - numericYear : numericYear
  const month = Number(field('month'))
  const day = Number(field('day'))
  const hour = Number(field('hour')) % 24
  const minute = Number(field('minute'))
  const wallSeconds = daysFromCivil(year, month, day) * 86400 + hour * 3600 + minute * 60
  return {
    wall: `${formatCivilDate({ year, month, day })}T${pad2(hour)}:${pad2(minute)}`,
    offset: wallSeconds - epochSeconds,
  }
}

/**
 * Validates a schedule and returns its canonical form.
 */
export function canonicalRecurrenceSchedule(input: RecurrenceScheduleV1): RecurrenceScheduleV1 {
  const schedule: RecurrenceScheduleV1 = { ...input }
  const limit = FREQUENCY_INTERVAL_LIMITS[schedule.frequency]
  if (limit === undefined) {
    throw new Error(`unknown frequency ${goQuote(schedule.frequency)}`)
  }
  if (schedule.interval < 1 || schedule.interval > limit) {
    throw new Error(`${schedule.frequency} interval must be 1..${limit}`)
  }
  let start: CivilDate
  try {
    start = parseTemplateDate(schedule.start_date)
  } catch (error) {
    throw new Error(`start_date: ${messageOf(error)}`)
  }
  parseRecurrenceLocalTime(schedule.local_time)
  recurrenceLocation(schedule.time_zone)

  if (schedule.frequency === RECURRENCE_WEEKLY) {
    const weekdays = schedule.weekdays ?? []
    if (weekdays.length === 0) {
      throw new Error('a weekly schedule must name 1..7 ISO weekdays')
    }
    if (weekdays.length > 7) {
      throw new Error('a weekly schedule must name at most 7 weekdays')
    }
    const sorted = [...weekdays].sort((left, right) => left - right)
    sorted.forEach((weekday, index) => {
      if (weekday < 1 || weekday > 7) {
        throw new Error(`weekday ${weekday} is not an ISO weekday 1..7`)
      }
      if (index > 0 && sorted[index - 1] === weekday) {
        throw new Error(`weekday ${weekday} is repeated`)
      }
    })
    schedule.weekdays = sorted
  } else {
    if ((schedule.weekdays ?? []).length !== 0) {
      throw new Error('only a weekly schedule names weekdays')
    }
    delete schedule.weekdays
  }

  const hasEndDate = (schedule.end_date ?? '') !== ''
  if (hasEndDate && schedule.count !== undefined) {
    throw new Error('a schedule terminates with exactly one of end_date and count')
  } else if (hasEndDate) {
    let end: CivilDate
    try {
      end = parseTemplateDate(schedule.end_date as string)
    } catch (error) {
      throw new Error(`end_date: ${messageOf(error)}`)
    }
    const endDays = daysFromCivil(end.year, end.month, end.day)
    const startDays = daysFromCivil(start.year, start.month, start.day)
    if (endDays < startDays) {
      throw new Error('end_date is earlier than start_date')
    }
    const horizon = daysFromCivil(start.year + MAX_RECURRENCE_HORIZON_YEARS, start.month, start.day)
    if (endDays > horizon) {
      throw new Error(`end_date must be within ${MAX_RECURRENCE_HORIZON_YEARS} years of start_date`)
    }
  } else if (schedule.count !== undefined) {
    if (schedule.count < 1 || schedule.count > MAX_RECURRENCE_COUNT) {
      throw new Error(`count must be 1..${MAX_RECURRENCE_COUNT}`)
    }
  } else {
    // An unbounded schedule would commit a repository to work nobody has looked
    // at since the day it was signed.
    throw new Error('a schedule must terminate with an end_date or a count')
  }

  if (!isRecurrenceMissed(schedule.missed)) {
    throw new Error(`unknown missed policy ${goQuote(schedule.missed)}`)
  }
  return schedule
}

/** Reports whether a schedule is valid and already canonical. */
export function validateRecurrenceSchedule(schedule: RecurrenceScheduleV1): void {
  const canonical = canonicalRecurrenceSchedule(schedule)
  if (!recurrenceScheduleEqual(canonical, schedule)) {
    throw new Error('recurrence schedule is not canonically ordered')
  }
}

function recurrenceScheduleEqual(left: RecurrenceScheduleV1, right: RecurrenceScheduleV1): boolean {
  if (
    left.enabled !== right.enabled ||
    left.frequency !== right.frequency ||
    left.interval !== right.interval ||
    left.start_date !== right.start_date ||
    left.local_time !== right.local_time ||
    left.time_zone !== right.time_zone ||
    (left.end_date ?? '') !== (right.end_date ?? '') ||
    left.missed !== right.missed
  ) {
    return false
  }
  if ((left.count === undefined) !== (right.count === undefined) || left.count !== right.count) {
    return false
  }
  const leftDays = left.weekdays ?? []
  const rightDays = right.weekdays ?? []
  return leftDays.length === rightDays.length && leftDays.every((day, index) => day === rightDays[index])
}

/**
 * The single canonical string a recurring task records in `recurrence_rule`.
 *
 * The task field is one opaque string, so the rule has one spelling, a fixed
 * field order, and a version marker: a reader of the task alone can parse it
 * back and recompute the series, which is what keeps the task's own signed state
 * -- rather than a worker's cursor -- the thing that says when it recurs.
 */
export function canonicalRecurrenceRule(input: RecurrenceScheduleV1): string {
  const schedule = canonicalRecurrenceSchedule(input)
  const parts = [
    RECURRENCE_EVALUATOR_REVISION_V1,
    `enabled=${schedule.enabled ? 'true' : 'false'}`,
    `freq=${schedule.frequency}`,
    `interval=${schedule.interval}`,
    `start=${schedule.start_date}`,
    `time=${schedule.local_time}`,
    `tz=${schedule.time_zone}`,
  ]
  if ((schedule.weekdays ?? []).length > 0) {
    parts.push(`weekdays=${(schedule.weekdays as number[]).join(',')}`)
  }
  if ((schedule.end_date ?? '') !== '') {
    parts.push(`end=${schedule.end_date as string}`)
  } else {
    parts.push(`count=${schedule.count as number}`)
  }
  parts.push(`missed=${schedule.missed}`)
  const rule = parts.join(';')
  if (goByteLength(rule) > MAX_RECURRENCE_RULE_BYTES) {
    throw new Error(`recurrence rule exceeds ${MAX_RECURRENCE_RULE_BYTES} bytes`)
  }
  return rule
}

/** Reads a canonical rule back into a schedule; the round trip must be exact. */
export function parseRecurrenceRule(rule: string): RecurrenceScheduleV1 {
  if (goByteLength(rule) > MAX_RECURRENCE_RULE_BYTES) {
    throw new Error(`recurrence rule exceeds ${MAX_RECURRENCE_RULE_BYTES} bytes`)
  }
  const parts = rule.split(';')
  if (parts.length === 0 || parts[0] !== RECURRENCE_EVALUATOR_REVISION_V1) {
    throw new Error(`recurrence rule must begin with ${RECURRENCE_EVALUATOR_REVISION_V1}`)
  }
  const schedule: RecurrenceScheduleV1 = {
    enabled: false,
    frequency: '',
    interval: 0,
    start_date: '',
    local_time: '',
    time_zone: '',
    missed: '',
  }
  const seen = new Set<string>()
  for (const part of parts.slice(1)) {
    const separator = part.indexOf('=')
    const name = separator < 0 ? '' : part.slice(0, separator)
    const value = separator < 0 ? '' : part.slice(separator + 1)
    if (separator < 0 || name === '') {
      throw new Error(`recurrence rule component ${goQuote(part)} is not name=value`)
    }
    if (seen.has(name)) {
      throw new Error(`recurrence rule repeats ${goQuote(name)}`)
    }
    seen.add(name)
    switch (name) {
      case 'enabled':
        if (value !== 'true' && value !== 'false') {
          throw new Error('recurrence rule enabled must be true or false')
        }
        schedule.enabled = value === 'true'
        break
      case 'freq':
        schedule.frequency = value
        break
      case 'interval': {
        const number = parseCanonicalInt64(value)
        if (number === undefined || number < 1n || number > 2147483647n) {
          throw new Error('recurrence rule interval must be a canonical positive integer')
        }
        schedule.interval = Number(number)
        break
      }
      case 'start':
        schedule.start_date = value
        break
      case 'time':
        schedule.local_time = value
        break
      case 'tz':
        schedule.time_zone = value
        break
      case 'weekdays':
        for (const day of value.split(',')) {
          const number = parseCanonicalInt64(day)
          if (number === undefined) {
            throw new Error(`recurrence rule weekday ${goQuote(day)} is not canonical`)
          }
          schedule.weekdays = [...(schedule.weekdays ?? []), Number(number)]
        }
        break
      case 'end':
        schedule.end_date = value
        break
      case 'count': {
        const number = parseCanonicalInt64(value)
        if (number === undefined || number < 1n || number > BigInt(MAX_RECURRENCE_COUNT)) {
          throw new Error(`recurrence rule count must be 1..${MAX_RECURRENCE_COUNT}`)
        }
        schedule.count = Number(number)
        break
      }
      case 'missed':
        schedule.missed = value
        break
      default:
        throw new Error(`recurrence rule names unknown component ${goQuote(name)}`)
    }
  }
  const canonical = canonicalRecurrenceSchedule(schedule)
  if (canonicalRecurrenceRule(canonical) !== rule) {
    throw new Error('recurrence rule is not canonically spelled')
  }
  return canonical
}

/**
 * The complete local calendar-date series a schedule defines, ascending.
 *
 * The series is a property of the schedule alone -- not of when it was
 * published, when it is evaluated, or what has already run -- so an occurrence
 * index means the same thing to every reader forever. Callers filter it; they
 * never renumber it.
 */
export function recurrenceLocalDates(input: RecurrenceScheduleV1): string[] {
  const schedule = canonicalRecurrenceSchedule(input)
  const start = parseTemplateDate(schedule.start_date)
  const startDays = daysFromCivil(start.year, start.month, start.day)
  const hasEndDate = (schedule.end_date ?? '') !== ''
  const endDays = hasEndDate
    ? (() => {
        const end = parseTemplateDate(schedule.end_date as string)
        return daysFromCivil(end.year, end.month, end.day)
      })()
    : 0
  const limit = schedule.count === undefined ? MAX_RECURRENCE_SERIES_LENGTH : schedule.count

  const dates: string[] = []
  /** Returns false when enumeration must stop. */
  const emit = (days: number): boolean => {
    if (days < startDays) {
      return true
    }
    if (hasEndDate && days > endDays) {
      return false
    }
    dates.push(formatCivilDate(civilFromDays(days)))
    return dates.length < limit
  }

  if (schedule.frequency === RECURRENCE_DAILY) {
    for (let step = 0; ; step += 1) {
      if (!emit(startDays + step * schedule.interval)) {
        break
      }
      if (step > MAX_RECURRENCE_SERIES_LENGTH) {
        throw new Error(`recurrence series exceeds ${MAX_RECURRENCE_SERIES_LENGTH} occurrences`)
      }
    }
  } else if (schedule.frequency === RECURRENCE_WEEKLY) {
    // Weeks are ISO weeks beginning Monday, counted from the week that contains
    // start_date. The first week may begin before start_date; its earlier
    // weekdays are simply not in the series.
    const weekStart = startDays - (isoWeekday(startDays) - 1)
    let running = true
    for (let step = 0; running; step += 1) {
      const base = weekStart + step * 7 * schedule.interval
      if (hasEndDate && base > endDays) {
        break
      }
      for (const weekday of schedule.weekdays as number[]) {
        if (!emit(base + weekday - 1)) {
          running = false
          break
        }
      }
      if (step > MAX_RECURRENCE_SERIES_LENGTH) {
        throw new Error(`recurrence series exceeds ${MAX_RECURRENCE_SERIES_LENGTH} occurrences`)
      }
    }
  } else {
    // The day-of-month comes from start_date. A month that has no such day is
    // skipped and does not consume the count: "the 31st" means the 31st, and
    // silently moving it to the 30th would make a monthly schedule produce dates
    // its author never wrote.
    const day = start.day
    for (let step = 0; ; step += 1) {
      const base = addMonthsToFirst({ year: start.year, month: start.month, day: 1 }, step * schedule.interval)
      const baseDays = daysFromCivil(base.year, base.month, base.day)
      if (hasEndDate && baseDays > endDays) {
        break
      }
      if (daysInMonth(base.year, base.month) < day) {
        if (step > MAX_RECURRENCE_SERIES_LENGTH) {
          throw new Error(`recurrence series exceeds ${MAX_RECURRENCE_SERIES_LENGTH} occurrences`)
        }
        continue
      }
      if (!emit(daysFromCivil(base.year, base.month, day))) {
        break
      }
      if (step > MAX_RECURRENCE_SERIES_LENGTH) {
        throw new Error(`recurrence series exceeds ${MAX_RECURRENCE_SERIES_LENGTH} occurrences`)
      }
    }
  }
  return dates
}

/**
 * Maps one local calendar date of a schedule onto the exact UTC instant it
 * occurs at.
 *
 * Two civil-time edge cases have to be *decided* rather than inherited, because
 * neither Go's `time.Date` nor JavaScript's `Date` guarantees a choice:
 *
 *  - A local time that does not exist (spring forward) is shifted forward by the
 *    zone's exact gap. The occurrence happens; it does not vanish.
 *  - A local time that exists twice (fall back) resolves to the earlier UTC
 *    instant. Work due at 01:30 is due the first time 01:30 happens.
 *
 * The probe-and-verify shape is copied from the Go reference on purpose: rather
 * than trusting a library's disambiguation, every offset in force within a day
 * either side is tried, and a candidate is accepted only if formatting it back
 * in the zone reproduces the wall clock that was asked for.
 */
export function resolveRecurrenceInstant(schedule: RecurrenceScheduleV1, localDate: string): number {
  parseRecurrenceLocalTime(schedule.local_time)
  const date = parseTemplateDate(localDate)
  const timeZone = recurrenceLocation(schedule.time_zone)
  const wall = `${localDate}T${schedule.local_time}`
  const naiveSeconds =
    daysFromCivil(date.year, date.month, date.day) * 86400 +
    Number(schedule.local_time.slice(0, 2)) * 3600 +
    Number(schedule.local_time.slice(3, 5)) * 60

  // One day either side covers every transition a civil calendar performs at
  // once.
  const offsets = new Set<number>()
  for (const probe of [naiveSeconds - 86400, naiveSeconds, naiveSeconds + 86400]) {
    offsets.add(readZone(timeZone, probe).offset)
  }
  const candidates = [...offsets].map((offset) => naiveSeconds - offset).sort((left, right) => left - right)

  const valid = candidates.filter((candidate) => readZone(timeZone, candidate).wall === wall)
  if (valid.length > 0) {
    // Ambiguous local times resolve to the earlier instant.
    return valid[0] as number
  }
  // The local time does not exist: shift forward past the gap, which is the
  // latest candidate -- the one computed with the pre-transition offset.
  return candidates[candidates.length - 1] as number
}

/**
 * The frozen identity of one occurrence.
 *
 * The framing is length-prefixed for the same reason the notification
 * idempotency key is: no two different component tuples may concatenate into one
 * string. Recurrence instantiation is at-least-once, so two runners will
 * sometimes derive this key twice; they must never derive two different
 * occurrences under it once.
 */
export function recurrenceOccurrenceKey(
  templateCoordinate: string,
  templateEventId: string,
  occurrenceUtc: number,
  index: number,
): string {
  if (!isTemplateCoordinate(templateCoordinate)) {
    throw new Error('occurrence template coordinate: not a template coordinate')
  }
  if (!isLowerHexId(templateEventId)) {
    throw new Error('occurrence template_event_id must be a lowercase event ID')
  }
  if (index < 0) {
    throw new Error('occurrence index must not be negative')
  }
  let preimage = `${RECURRENCE_OCCURRENCE_FRAMING_V1}\n`
  const fields: readonly (readonly [string, string])[] = [
    ['evaluator_revision', RECURRENCE_EVALUATOR_REVISION_V1],
    ['template_coordinate', templateCoordinate],
    ['template_event_id', templateEventId],
    ['occurrence_utc', String(occurrenceUtc)],
    ['occurrence_index', String(index)],
  ]
  for (const [name, value] of fields) {
    preimage += `${name}=${goByteLength(value)}:${value}\n`
  }
  return sha256HexOfString(preimage)
}

/** The deterministic task ID one occurrence key names. */
export function recurrenceTaskId(occurrenceKey: string): string {
  if (!isLowerHexId(occurrenceKey)) {
    throw new Error('occurrence key must be a lowercase SHA-256 digest')
  }
  return RECURRENCE_TASK_ID_PREFIX_V1 + occurrenceKey
}

/** Recovers the occurrence key a deterministic task ID names. */
export function parseRecurrenceTaskId(taskId: string): string {
  if (!taskId.startsWith(RECURRENCE_TASK_ID_PREFIX_V1)) {
    throw new Error('task ID is not a recurrence instance')
  }
  const key = taskId.slice(RECURRENCE_TASK_ID_PREFIX_V1.length)
  if (!isLowerHexId(key)) {
    throw new Error('recurrence task ID must carry a lowercase SHA-256 occurrence key')
  }
  return key
}
