import { useState } from 'preact/hooks'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import type { AdminSnapshot, CustomerOpsConfigRow } from '../../domain/entities/admin-types'

/**
 * The customer-operations configuration surface: the ordered routing table,
 * the per-tier SLA table, and the conversation origin allowlist. Every submit
 * is a typed registry action (routing/rules-set, sla/policy-set,
 * conversation/origins-set) under CAS against the Worker-qualified revision —
 * the same authority discipline as every other admin panel.
 */
function ConfigEditor({ title, headingId, row, disabled, seed, submitLabel, onSubmit }: {
  title: string
  headingId: string
  row: CustomerOpsConfigRow | null
  disabled: boolean
  seed: Readonly<Record<string, unknown>>
  submitLabel: string
  onSubmit: (data: Readonly<Record<string, unknown>>, expectedEventId: string | null) => void
}) {
  const [text, setText] = useState(() => JSON.stringify(row?.data ?? seed, null, 2))
  const [problem, setProblem] = useState<string | null>(null)
  return <section aria-labelledby={headingId}>
    <h4 id={headingId}>{title}</h4>
    <p>{row === null ? 'No signed revision is published yet.' : <>Current revision <code>{row.sourceEventId.slice(0, 12)}…</code></>}</p>
    <form onSubmit={(event) => {
      event.preventDefault()
      try {
        const parsed = JSON.parse(text) as unknown
        if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) throw new Error('the document must be one JSON object')
        setProblem(null)
        onSubmit(parsed as Readonly<Record<string, unknown>>, row?.sourceEventId ?? null)
      } catch (error) {
        setProblem((error as Error).message)
      }
    }}>
      <fieldset disabled={disabled}>
        <label>
          <span>{title} document</span>
          <textarea rows={10} value={text} onInput={(event) => setText(event.currentTarget.value)} aria-describedby={`${headingId}-problem`} />
        </label>
        <p id={`${headingId}-problem`} role="alert">{problem}</p>
        <button type="submit">{submitLabel}</button>
      </fieldset>
    </form>
  </section>
}

export function CustomerOpsPanel({ snapshot, disabled, onConfirm }: {
  snapshot: AdminSnapshot
  disabled: boolean
  onConfirm: (action: AdminAction, label: string) => void
}) {
  const repository = snapshot.repository
  const policy = snapshot.viewer.policy ?? ''
  const policyEventId = snapshot.viewer.policyEventId ?? ''
  const seed = { repository, policy, policy_event_id: policyEventId }
  return <section aria-labelledby="customer-ops-heading">
    <h3 id="customer-ops-heading">Customer operations</h3>
    <p>
      Routing, SLA targets, and conversation origins are signed repository
      state published through the registry with compare-and-set. The breach
      timers themselves are derived by the notification worker, never here.
    </p>
    <ConfigEditor title="Routing rules" headingId="routing-rules-heading" row={snapshot.customerOps.routingRules} disabled={disabled}
      seed={{ schema: 'manifest.routing-rule.v1', ...seed, rules: [] }} submitLabel="Review routing rules"
      onSubmit={(data, expectedEventId) => onConfirm({ type: 'set-routing-rules', data, expectedEventId }, 'Publish the ordered routing table')} />
    <ConfigEditor title="SLA policy" headingId="sla-policy-heading" row={snapshot.customerOps.slaPolicy} disabled={disabled}
      seed={{ schema: 'manifest.sla-policy.v1', ...seed, tiers: [] }} submitLabel="Review SLA policy"
      onSubmit={(data, expectedEventId) => onConfirm({ type: 'set-sla-policy', data, expectedEventId }, 'Publish the per-tier SLA table')} />
    <ConfigEditor title="Conversation origins" headingId="conversation-origins-heading" row={snapshot.customerOps.conversationOrigins} disabled={disabled}
      seed={{ schema: 'manifest.conversation-origins.v1', ...seed, origins: [] }} submitLabel="Review conversation origins"
      onSubmit={(data, expectedEventId) => onConfirm({ type: 'set-conversation-origins', data, expectedEventId }, 'Publish the conversation origin allowlist')} />
  </section>
}
