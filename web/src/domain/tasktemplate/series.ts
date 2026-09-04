import { messageOf } from './identity'
import { recurrenceLocalDates, resolveRecurrenceInstant } from './recurrence-contract'
import { REASON_TEMPLATE_INVALID, refuse, type RecurrenceScheduleV1 } from './types'

/**
 * One schedule's complete series, resolved once.
 *
 * A plan does not recompute the calendar per occurrence, and -- more
 * importantly -- membership in this list is what proves an occurrence is real.
 * Recomputing an occurrence key alone would prove nothing: a key is a digest of
 * the tuple it is given, so every instant has a self-consistent key.
 */
export interface SeriesPoint {
  readonly index: number
  readonly local: string
  readonly utc: number
}

export function resolveSeries(schedule: RecurrenceScheduleV1): SeriesPoint[] {
  let dates: string[]
  try {
    dates = recurrenceLocalDates(schedule)
  } catch (error) {
    throw refuse(REASON_TEMPLATE_INVALID, `recurrence series: ${messageOf(error)}`)
  }
  return dates.map((date, index) => {
    let instant: number
    try {
      instant = resolveRecurrenceInstant(schedule, date)
    } catch (error) {
      throw refuse(REASON_TEMPLATE_INVALID, `recurrence instant: ${messageOf(error)}`)
    }
    return { index, local: `${date}T${schedule.local_time}`, utc: instant }
  })
}

export function nextInSeries(series: readonly SeriesPoint[], after: number): number | undefined {
  for (const point of series) {
    if (point.utc > after) {
      return point.utc
    }
  }
  return undefined
}

/** The single-schedule form used when one instantiation records its own next instant. */
export function nextOccurrenceAfter(schedule: RecurrenceScheduleV1, after: number): number | undefined {
  return nextInSeries(resolveSeries(schedule), after)
}
