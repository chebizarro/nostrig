import type { CustomerV1, SlaClockStates, SLATierTarget } from './customer-entities'

/** One validated customer directory row plus its revision pin. */
export interface CustomerDirectoryRow {
  readonly coordinate: string
  readonly customer: CustomerV1
  readonly sourceEventId: string
}

export interface CustomerRequestClock {
  readonly coordinate: string
  readonly title: string
  readonly state: string
  readonly submittedAt: number
  readonly customer: string
  readonly tier: string
  readonly clocks: SlaClockStates
}

export interface CustomerDirectoryModel {
  /**
   * Visibility before counts: a viewer without an active grant (or ownership)
   * learns neither the rows nor how many there are.
   */
  readonly visible: boolean
  readonly reason: string | null
  readonly count: number
  readonly rows: readonly CustomerDirectoryRow[]
  readonly slaTiers: readonly SLATierTarget[] | null
  readonly slaPolicyEventId: string | null
  /**
   * Per-request clock readings at the render cut, for the directory detail
   * and the reports panel. This is a qualified display reading from local
   * projections; full attainment reports with coverage evidence come from
   * `manifest customer report` (CLI), never from the browser.
   */
  readonly requests: readonly CustomerRequestClock[]
  readonly evaluatedAt: number
}
