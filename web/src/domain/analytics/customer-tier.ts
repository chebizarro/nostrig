/**
 * The browser port of the customer-tier attribution the analytics series
 * groups by (internal/analytics/derive.go), which is itself the customer
 * report's rule from nostrig-4k5.5.
 *
 * The rule has two halves and they read different things, which is the whole
 * subtlety:
 *
 *   - The CURRENT customer projection decides WHICH customer owns an intake:
 *     the first unarchived customer whose request links name it, by
 *     coordinate order.
 *   - The RETAINED REVISION HISTORY decides WHAT TIER that customer held at
 *     the intake's admission cut — the instant the request was submitted, not
 *     the instant the question is asked.
 *
 * A customer that was "standard" when a request arrived and is "enterprise"
 * today attributes that request's work to "standard". Reading the current
 * tier would silently restate history every time a customer was upgraded,
 * which is exactly the number a renewal conversation must not get wrong.
 *
 * Where several accepted intakes link one task, the earliest decision by
 * (created_at, event_id) attributes it.
 */
import { foldIntakeHistory } from '../entities/intake-fold'
import { validateCustomerData } from '../entities/customer-entities'
import type {
  IntakeDecision, IntakeFoldInput, IntakePolicy, IntakeRevision,
} from '../entities/intake-types'
import { KIND_COLLABORATION_ENTITY, KIND_OPERATION } from '../protocol/coordinates'
import { validateIntakeRequestEvent } from '../protocol/intake-events'
import { validateTriageDecisionEvent } from '../protocol/triage-events'
import { supersedes } from '../protocol/validate'
import type { NostrEvent } from '../wire/nostr-event'
import { currentRevision, entityRevisions, type EntityRevision } from './entities'

export interface TierAttribution {
  readonly tier: string
  readonly decidedAt: number
  readonly decision: string
  readonly evidence: readonly string[]
}

/**
 * The customer revision in force at an admission cut: the latest retained
 * revision signed AT OR BEFORE the instant, or the root revision when the
 * whole customer was created later.
 *
 * The floor is deliberate and matches Go: a customer created after a request
 * it later claims still attributes that request at its own earliest known
 * tier rather than dropping the attribution.
 */
export function customerRevisionAtCut(
  revisions: readonly EntityRevision[], at: number,
): EntityRevision | undefined {
  if (revisions.length === 0) return undefined
  // The winner of a created_at tie is the LOWER event id, as supersedes()
  // decides; sorting through it (winner last) keeps this cut consistent with
  // currentRevision instead of reimplementing the rule as highest-id-wins
  // (nostrig-dkrb).
  const ordered = [...revisions].sort((left, right) =>
    supersedes({ created_at: right.createdAt, id: right.eventId },
      { created_at: left.createdAt, id: left.eventId }) ? -1 : 1)
  let cut = ordered[0] as EntityRevision
  for (const revision of ordered) {
    if (revision.createdAt > at) break
    cut = revision
  }
  return cut
}

interface CustomerFamily {
  readonly coordinate: string
  readonly revisions: EntityRevision[]
  readonly tier: string
  readonly archived: boolean
  readonly intakeRefs: ReadonlySet<string>
}

function customerFamilies(events: readonly NostrEvent[]): CustomerFamily[] {
  const families: CustomerFamily[] = []
  for (const [coordinate, revisions] of entityRevisions(events)) {
    const customerRevisions = revisions.filter((revision) => revision.type === 'customer')
    if (customerRevisions.length === 0) continue
    const current = currentRevision(customerRevisions)
    if (current === undefined) continue
    let decoded
    try {
      decoded = validateCustomerData(JSON.stringify(current.data), current.scope, current.id).value
    } catch {
      // A revision this validator refuses is not evidence. The series that
      // reads this declares its own coverage; it never guesses a tier.
      continue
    }
    const intakeRefs = new Set(
      (decoded.request_links ?? []).filter((link) => link.kind === 'intake').map((link) => link.ref),
    )
    families.push({
      coordinate, revisions: customerRevisions, tier: decoded.tier,
      archived: decoded.archived_at !== undefined, intakeRefs,
    })
  }
  return families.sort((left, right) => (left.coordinate < right.coordinate ? -1 : 1))
}

/** Mirrors Go attributeIntakeTier: one intake's customer tier at its admission cut. */
function attributeIntakeTier(
  families: readonly CustomerFamily[], intake: string, submittedAt: number,
): { tier: string; evidence: string[] } {
  for (const family of families) {
    if (!family.intakeRefs.has(intake)) continue
    // The first unarchived link decides, and it decides alone: if it cannot
    // be resolved the attribution is empty rather than falling through to a
    // customer the rule did not choose.
    if (family.archived) continue
    const cut = customerRevisionAtCut(family.revisions, submittedAt)
    if (cut === undefined) return { tier: '', evidence: [] }
    let tier = ''
    try {
      tier = validateCustomerData(JSON.stringify(cut.data), cut.scope, cut.id).value.tier
    } catch {
      return { tier: '', evidence: [] }
    }
    return { tier, evidence: [cut.eventId] }
  }
  return { tier: '', evidence: [] }
}

const UNRESOLVED_POLICY: IntakePolicy = {
  Repository: '', Policy: '', PolicyEventID: '', Settings: { writers: null },
}

/**
 * Maps tasks to customer tiers through APPLIED triage/accept decisions.
 *
 * The applied set comes from the certified intake fold, not from a local
 * guess: a decision pinned to a revision this workspace has not seen is
 * pending, one pinned to another intake's revision is rejected, and neither
 * attributes anything. That classification is policy-independent — the policy
 * decides admission disposition, never which decisions applied — so this
 * derivation stays a pure function of the signed evidence it is handed.
 */
export function deriveTierAttributions(
  events: readonly NostrEvent[], repository: string, windowTo: number,
): Map<string, TierAttribution> {
  const revisions: IntakeRevision[] = []
  const decisions: IntakeDecision[] = []
  for (const event of events) {
    if (event.kind === KIND_COLLABORATION_ENTITY) {
      try {
        const revision = validateIntakeRequestEvent(event)
        if (revision.request.repository === repository) revisions.push(revision)
      } catch {
        continue
      }
    } else if (event.kind === KIND_OPERATION) {
      try {
        decisions.push(validateTriageDecisionEvent(event))
      } catch {
        continue
      }
    }
  }
  if (revisions.length === 0) return new Map()

  const families = customerFamilies(events)
  const knownRevisions = Object.fromEntries(revisions.map((revision) =>
    [revision.event_id, { coordinate: revision.coordinate, created_at: revision.created_at, request: revision.request }]))
  const knownDecisionIntake = Object.fromEntries(decisions.map((decision) => [decision.event_id, decision.payload.intake]))

  const out = new Map<string, TierAttribution>()
  for (const coordinate of [...new Set(revisions.map((revision) => revision.coordinate))].sort()) {
    const input: IntakeFoldInput = {
      coordinate,
      revisions: revisions.filter((revision) => revision.coordinate === coordinate),
      decisions: decisions.filter((decision) => decision.payload.intake === coordinate),
      policy: UNRESOLVED_POLICY, policy_resolved: false,
      configuration: {}, configuration_resolved: false,
      known_revisions: knownRevisions, known_decision_intake: knownDecisionIntake,
      evaluation_instant: windowTo,
    }
    const { fold } = foldIntakeHistory(input)
    if (!fold.has_request) continue
    const applied = new Set(fold.applied ?? [])
    const submittedAt = fold.submitted_at ?? 0

    for (const decision of input.decisions as IntakeDecision[]) {
      if (decision.op !== 'triage/accept') continue
      const linked = decision.payload.linked_task ?? ''
      if (linked === '') continue
      if (!applied.has(decision.event_id)) continue
      // The evaluation cut applies to attribution evidence too.
      if (decision.created_at >= windowTo) continue

      const existing = out.get(linked)
      if (existing !== undefined) {
        if (existing.decidedAt < decision.created_at ||
          (existing.decidedAt === decision.created_at && existing.decision <= decision.event_id)) continue
      }
      const attribution = attributeIntakeTier(families, coordinate, submittedAt)
      if (attribution.tier === '') continue
      out.set(linked, {
        tier: attribution.tier,
        decidedAt: decision.created_at,
        decision: decision.event_id,
        evidence: [...attribution.evidence, decision.event_id, fold.current_event_id ?? ''],
      })
    }
  }
  return out
}
