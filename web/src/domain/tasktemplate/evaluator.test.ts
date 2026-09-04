import { describe, expect, it } from 'vitest'
import { loadCorpus } from '../../test/corpus'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonValue } from '../wire/types'
import { decodeIssueInstantiationInput, decodeRecurrenceRequest } from './decode'
import { encodeIssueInstantiation, encodeRecurrencePlan } from './encode'
import { instantiateIssue } from './instantiate'
import { evaluateRecurrence } from './recurrence'
import {
  canonicalRecurrenceRule,
  parseRecurrenceRule,
  recurrenceLocalDates,
  recurrenceLocation,
  resolveRecurrenceInstant,
} from './recurrence-contract'
import {
  REASON_OCCURRENCE_INVALID,
  TemplateRefusal,
  type RecurrenceRequest,
  type RecurrenceScheduleV1,
} from './types'

/**
 * The behaviours the 12 golden vectors do not reach.
 *
 * The corpus certifies equivalence with Go wherever Go froze an answer; it does
 * not, and cannot, cover every branch. These cases are read directly off the Go
 * reference -- fall-back ambiguity, ISO week counting, rule round-tripping,
 * occurrence forgery, override clearing -- and are asserted against values
 * computed independently of this implementation, so a wrong port cannot make
 * them pass by agreeing with itself.
 */

function fixture(name: string): Record<string, unknown> {
  const file = loadCorpus('tasktemplate').find((entry) => entry.name === `${name}.json`)
  if (file === undefined) {
    throw new Error(`missing corpus file ${name}`)
  }
  return JSON.parse(encodeGoJson(file.value)) as Record<string, unknown>
}

function recurrenceFixture(name: string): RecurrenceRequest {
  return decodeRecurrenceRequest(fixture(name).recurrence)
}

function withSchedule(request: RecurrenceRequest, schedule: RecurrenceScheduleV1): RecurrenceRequest {
  const templates = (request.templates ?? []).map((candidate) => ({
    ...candidate,
    template: {
      ...candidate.template,
      issue: { ...(candidate.template.issue ?? { title_pattern: 'x' }), recurrence: schedule },
    },
  }))
  return { ...request, templates }
}

const NEW_YORK_DAILY: RecurrenceScheduleV1 = {
  enabled: true,
  frequency: 'daily',
  interval: 1,
  start_date: '2026-11-01',
  local_time: '01:30',
  time_zone: 'America/New_York',
  count: 1,
  missed: 'catch-up',
}

describe('civil time is decided, not inherited', () => {
  it('resolves a fall-back ambiguity to the earlier instant', () => {
    // 2026-11-01 01:30 happens twice in New York: once at 05:30Z under EDT and
    // again at 06:30Z under EST. Work due at 01:30 is due the first time 01:30
    // happens. Both instants are computed here from the calendar, not from this
    // implementation.
    expect(resolveRecurrenceInstant(NEW_YORK_DAILY, '2026-11-01')).toBe(1793511000)
    expect(resolveRecurrenceInstant(NEW_YORK_DAILY, '2026-11-01')).not.toBe(1793514600)
  })

  it('shifts a spring-forward gap forward by the zone gap rather than dropping it', () => {
    // 2026-03-08 02:30 does not exist in New York. The occurrence happens, at
    // the instant the pre-transition offset names: 07:30Z, which reads 03:30 EDT.
    const gap = { ...NEW_YORK_DAILY, start_date: '2026-03-08', local_time: '02:30' }
    expect(resolveRecurrenceInstant(gap, '2026-03-08')).toBe(1772955000)
  })

  it('reads the same instant whatever the host zone is set to', () => {
    // The schedule names a place, so the answer must not move when the machine
    // does. This flips the process zone between two computations of the same
    // occurrence: a resolver that reached for the ambient zone -- or the ambient
    // clock -- would produce two different instants, and two different
    // occurrence keys for one piece of work.
    const original = process.env.TZ
    try {
      process.env.TZ = 'Pacific/Kiritimati'
      const east = resolveRecurrenceInstant(NEW_YORK_DAILY, '2026-11-01')
      process.env.TZ = 'Pacific/Honolulu'
      const west = resolveRecurrenceInstant(NEW_YORK_DAILY, '2026-11-01')
      expect(east).toBe(1793511000)
      expect(west).toBe(east)
    } finally {
      if (original === undefined) {
        delete process.env.TZ
      } else {
        process.env.TZ = original
      }
    }
  })

  it('refuses a zone that names the reader rather than a place', () => {
    expect(() => recurrenceLocation('Local')).toThrow(/not the reader/)
    expect(() => recurrenceLocation('')).toThrow(/required/)
    expect(() => recurrenceLocation(' UTC')).toThrow(/whitespace/)
    expect(() => recurrenceLocation('Mars/Olympus')).toThrow(/not a known IANA zone/)
    // A case variant is not the zone's name: Go's tzdata lookup is exact.
    expect(() => recurrenceLocation('america/new_york')).toThrow(/not canonically named/)
  })
})

describe('the calendar vocabulary', () => {
  it('skips months with no such day without consuming the count', () => {
    expect(
      recurrenceLocalDates({
        enabled: true,
        frequency: 'monthly',
        interval: 1,
        start_date: '2026-01-31',
        local_time: '18:00',
        time_zone: 'UTC',
        count: 4,
        missed: 'catch-up',
      }),
    ).toEqual(['2026-01-31', '2026-03-31', '2026-05-31', '2026-07-31'])
  })

  it('counts weeks as ISO weeks from the week containing the start date', () => {
    // 2026-01-07 is a Wednesday, so its ISO week began Monday 2026-01-05. The
    // Monday before the start date is in the week but not in the series.
    expect(
      recurrenceLocalDates({
        enabled: true,
        frequency: 'weekly',
        interval: 1,
        start_date: '2026-01-07',
        local_time: '09:00',
        time_zone: 'UTC',
        weekdays: [1, 3],
        count: 4,
        missed: 'catch-up',
      }),
    ).toEqual(['2026-01-07', '2026-01-12', '2026-01-14', '2026-01-19'])
  })

  it('round-trips exactly one spelling of one rule', () => {
    const schedule: RecurrenceScheduleV1 = {
      enabled: true,
      frequency: 'weekly',
      interval: 2,
      start_date: '2026-01-05',
      local_time: '09:00',
      time_zone: 'Europe/Lisbon',
      weekdays: [3, 1],
      count: 10,
      missed: 'latest-only',
    }
    const rule = canonicalRecurrenceRule(schedule)
    expect(rule).toBe(
      'manifest.recurrence.v1;enabled=true;freq=weekly;interval=2;start=2026-01-05;time=09:00;tz=Europe/Lisbon;weekdays=1,3;count=10;missed=latest-only',
    )
    expect(parseRecurrenceRule(rule)).toEqual({ ...schedule, weekdays: [1, 3] })
    expect(() => parseRecurrenceRule(`${rule};extra=1`)).toThrow(/unknown component/)
    expect(() => parseRecurrenceRule(rule.replace('weekdays=1,3', 'weekdays=3,1'))).toThrow(
      /not canonically spelled/,
    )
  })

  it('refuses a schedule that never ends', () => {
    expect(() =>
      canonicalRecurrenceRule({
        enabled: true,
        frequency: 'daily',
        interval: 1,
        start_date: '2026-01-01',
        local_time: '09:00',
        time_zone: 'UTC',
        missed: 'catch-up',
      }),
    ).toThrow(/must terminate/)
  })
})

describe('a plan is a function of its facts', () => {
  it('suppresses occurrences a prior instance already covers', () => {
    const request = recurrenceFixture('recurrence-catch-up')
    const full = evaluateRecurrence(request)
    const covered = (full.occurrences ?? [])[0]
    expect(covered).toBeDefined()
    const suppressed = evaluateRecurrence({
      ...request,
      prior: [
        {
          template_coordinate: (covered as { template_coordinate: string }).template_coordinate,
          occurrence_utc: (covered as { occurrence_utc: number }).occurrence_utc,
        },
      ],
    })
    expect((suppressed.occurrences ?? []).length).toBe((full.occurrences ?? []).length - 1)
    expect((suppressed.occurrences ?? []).map((entry) => entry.occurrence_utc)).not.toContain(
      (covered as { occurrence_utc: number }).occurrence_utc,
    )
  })

  it('is deterministic: the same facts produce the same bytes', () => {
    const request = recurrenceFixture('recurrence-monthly-skips-absent-days')
    const first = encodeGoJson(encodeRecurrencePlan(evaluateRecurrence(request)) as JsonValue)
    const second = encodeGoJson(encodeRecurrencePlan(evaluateRecurrence(request)) as JsonValue)
    expect(first).toBe(second)
  })

  it('bounds one plan and says the remainder is still due', () => {
    const request = withSchedule(recurrenceFixture('recurrence-catch-up'), {
      enabled: true,
      frequency: 'daily',
      interval: 1,
      start_date: '2026-01-01',
      local_time: '09:00',
      time_zone: 'UTC',
      count: 40,
      missed: 'catch-up',
    })
    const plan = evaluateRecurrence({ ...request, at: 1893456000, limit: 5 })
    expect((plan.occurrences ?? []).length).toBe(5)
    expect(plan.evidence.truncated).toBe(true)
    expect(plan.evidence.occurrence_count).toBe(5)
  })
})

describe('an occurrence cannot be forged', () => {
  it('refuses an instant the schedule never produces', () => {
    const request = recurrenceFixture('recurrence-catch-up')
    const candidate = (request.templates ?? [])[0]
    if (candidate === undefined) {
      throw new Error('the catch-up vector carries no template')
    }
    const real = (evaluateRecurrence(request).occurrences ?? [])[0]
    if (real === undefined) {
      throw new Error('the catch-up vector produced no occurrence')
    }
    const issueInput = decodeIssueInstantiationInput(fixture('issue-defaults-and-provenance').issue)
    // One second past a real occurrence. The key would still be self-consistent
    // -- a key is a digest of whatever tuple it is given -- so what refuses this
    // is series membership, which is the only thing that can.
    const forged = {
      ...issueInput,
      revision: {
        ...issueInput.revision,
        revision: {
          coordinate: candidate.coordinate,
          event_id: candidate.event_id,
          created_at: candidate.created_at,
          template: candidate.template,
        },
      },
      occurrence: { utc: real.occurrence_utc + 1, local: '', index: real.index, key: '' },
    }
    let caught: unknown
    try {
      instantiateIssue(forged)
    } catch (error) {
      caught = error
    }
    expect(caught).toBeInstanceOf(TemplateRefusal)
    expect((caught as TemplateRefusal).reason).toBe(REASON_OCCURRENCE_INVALID)
  })
})

describe('override precedence', () => {
  it('clears a default when a field is stated empty and keeps it when unstated', () => {
    const input = decodeIssueInstantiationInput(fixture('issue-defaults-and-provenance').issue)
    const defaulted = instantiateIssue(input)
    expect(defaulted.description).toBe('Summarize the week.')

    const cleared = instantiateIssue({ ...input, overrides: { ...input.overrides, description: '' } })
    expect(cleared.description).toBeUndefined()
    // The cleared answer is a different answer, and its evidence says so.
    expect(cleared.evidence.result_digest).not.toBe(defaulted.evidence.result_digest)
    expect(encodeGoJson(encodeIssueInstantiation(cleared) as JsonValue)).not.toContain('Summarize the week.')
  })

  it('replaces a collection wholesale rather than merging with the template', () => {
    const input = decodeIssueInstantiationInput(fixture('issue-defaults-and-provenance').issue)
    const replaced = instantiateIssue({ ...input, overrides: { ...input.overrides, label_ids: ['bug'] } })
    expect(replaced.label_ids).toEqual(['bug'])
    const cleared = instantiateIssue({ ...input, overrides: { ...input.overrides, label_ids: [] } })
    expect(cleared.label_ids).toBeUndefined()
  })
})
