import { frontierDigest } from '../protocol/validate'

/**
 * The pure conversation fold: the observed-remove set both languages must
 * compute identically, certified byte-identical against the Go corpus in
 * internal/protocol/testdata/web/v1/conversation-fold.json. Evidence verdicts
 * (origins allowed, customer linked) are INPUT here: this fold consults no
 * store, no clock, and no network, and it never dereferences a URL.
 */

export type ConversationEvidenceVerdict = 'ready' | 'missing' | 'denied'
export type ConversationTargetKind = 'task' | 'intake'
export const MAX_CONVERSATION_REFERENCES = 64

export interface ConversationReference {
  readonly kind: 'email' | 'slack' | 'url'
  readonly label: string
  readonly url: string
}

export interface ConversationFoldEvent {
  readonly event_id: string
  readonly created_at: number
  readonly op: 'conversation/link' | 'conversation/unlink'
  readonly parents?: readonly string[]
  readonly payload: {
    readonly schema: string
    readonly target_kind: ConversationTargetKind
    readonly target: string
    readonly reference_id: string
    readonly reference?: ConversationReference
    readonly previous_frontier_digest?: string
    readonly origins?: string
    readonly origins_event_id?: string
    readonly customer?: string
    readonly customer_event_id?: string
  }
}

export interface ConversationFoldInput {
  readonly target_kind: ConversationTargetKind
  readonly target: string
  readonly target_found: boolean
  readonly events?: readonly ConversationFoldEvent[]
  readonly evidence?: Readonly<Record<string, ConversationEvidenceVerdict>>
}

export interface ConversationReferenceState {
  readonly reference_id: string
  readonly reference: ConversationReference
}

export interface ConversationFoldResult {
  readonly references?: readonly ConversationReferenceState[]
  readonly applied?: readonly string[]
  readonly pending?: readonly string[]
  readonly rejected?: readonly string[]
  readonly frontier?: readonly string[]
  readonly frontier_digest: string
  readonly complete: boolean
}

const EMPTY_REFERENCE: ConversationReference = { kind: 'url', label: '', url: '' }

export function foldConversationHistory(input: ConversationFoldInput): ConversationFoldResult {
  const events = [...(input.events ?? [])].sort((left, right) =>
    left.created_at !== right.created_at ? left.created_at - right.created_at : left.event_id < right.event_id ? -1 : 1,
  )
  const byId = new Map(events.map((event) => [event.event_id, event]))
  const eligible = new Set<string>()
  const ancestors = new Map<string, Set<string>>()
  const live = new Map<string, Map<string, ConversationReference>>()
  const applied: string[] = []
  const pending: string[] = []
  const rejected: string[] = []
  for (const event of events) {
    let missing = !input.target_found
    const ancestry = new Set<string>()
    for (const parent of event.parents ?? []) {
      if (!byId.has(parent) || !eligible.has(parent)) {
        missing = true
        continue
      }
      ancestry.add(parent)
      for (const ancestor of ancestors.get(parent) ?? []) ancestry.add(ancestor)
    }
    if (missing) {
      pending.push(event.event_id)
      continue
    }
    if (event.op === 'conversation/link') {
      const verdict = input.evidence?.[event.event_id] ?? 'missing'
      if (verdict === 'missing') {
        pending.push(event.event_id)
        continue
      }
      if (verdict === 'denied') {
        rejected.push(event.event_id)
        continue
      }
      if (!live.has(event.payload.reference_id) && live.size >= MAX_CONVERSATION_REFERENCES) {
        rejected.push(event.event_id)
        continue
      }
      const dots = live.get(event.payload.reference_id) ?? new Map<string, ConversationReference>()
      dots.set(event.event_id, event.payload.reference ?? EMPTY_REFERENCE)
      live.set(event.payload.reference_id, dots)
    } else {
      const dots = live.get(event.payload.reference_id)
      let removed = false
      for (const dot of [...(dots?.keys() ?? [])]) {
        if (ancestry.has(dot)) {
          dots!.delete(dot)
          removed = true
        }
      }
      if (!removed) {
        rejected.push(event.event_id)
        continue
      }
      if (dots !== undefined && dots.size === 0) live.delete(event.payload.reference_id)
    }
    eligible.add(event.event_id)
    ancestors.set(event.event_id, ancestry)
    applied.push(event.event_id)
  }
  const frontierSet = new Set(applied)
  for (const event of events) {
    if (!eligible.has(event.event_id)) continue
    for (const parent of event.parents ?? []) frontierSet.delete(parent)
  }
  const compare = (left: string, right: string): number => (left === right ? 0 : left < right ? -1 : 1)
  const frontier = [...frontierSet].sort(compare)
  const references: ConversationReferenceState[] = [...live.entries()]
    .map(([id, dots]) => {
      const dotIds = [...dots.keys()].sort(compare)
      return { reference_id: id, reference: dots.get(dotIds[dotIds.length - 1]!)! }
    })
    .sort((left, right) => compare(left.reference_id, right.reference_id))
  applied.sort(compare)
  pending.sort(compare)
  rejected.sort(compare)
  return {
    ...(references.length === 0 ? {} : { references }),
    ...(applied.length === 0 ? {} : { applied }),
    ...(pending.length === 0 ? {} : { pending }),
    ...(rejected.length === 0 ? {} : { rejected }),
    ...(frontier.length === 0 ? {} : { frontier }),
    frontier_digest: frontierDigest(frontier),
    complete: pending.length === 0,
  }
}
