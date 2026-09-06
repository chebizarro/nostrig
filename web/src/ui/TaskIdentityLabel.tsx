import type { AliasStanding } from '../domain/identity/display-alias'

/**
 * How a task is named on screen.
 *
 * The canonical id is always present, because it is the only name that is
 * guaranteed to resolve. An alias is shown when there is one, and its standing
 * is shown with it: a provisional alias quoted as though the coordinator had
 * agreed to it is a name only one person can look up.
 */
const STANDING_NOTE: Readonly<Record<AliasStanding, string>> = {
  certified: 'certified by the coordinator',
  provisional: 'provisional — not yet certified by the coordinator',
  imported: 'imported alias, not a display name',
}

export function TaskIdentityLabel({
  taskId,
  displayLabel,
  standing,
  otherAliases,
}: {
  taskId: string
  displayLabel: string
  standing: AliasStanding
  otherAliases?: readonly string[]
}) {
  const showsAlias = displayLabel !== taskId
  return (
    <span class="identity" data-testid="task-identity" data-standing={standing}>
      <span class="identity-label">{displayLabel}</span>
      {showsAlias && (
        <span
          class={`identity-standing identity-${standing}`}
          title={STANDING_NOTE[standing]}
          data-testid="alias-standing"
        >
          {standing}
        </span>
      )}
      {showsAlias && (
        <code class="identity-canonical" data-testid="canonical-id">
          {taskId}
        </code>
      )}
      {otherAliases !== undefined && otherAliases.length !== 0 && (
        <span class="identity-other" data-testid="other-aliases">
          {otherAliases.map((alias) => (
            <span key={alias} class="identity-standing identity-imported" data-testid="imported-alias" title={STANDING_NOTE.imported}>
              {alias} · imported
            </span>
          ))}
        </span>
      )}
    </span>
  )
}
