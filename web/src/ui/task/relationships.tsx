import type { TaskRelationships } from '../../worker/messages'

export function Relationships({ relationships }: { relationships: TaskRelationships }) {
  return (
    <section aria-labelledby="relationships-heading">
      <h3 id="relationships-heading">Relationships</h3>
      <dl class="task-detail" data-testid="task-relationships">
        <dt>Parent</dt><dd>{relationships.parentId ?? 'none'}</dd>
        <dt>Projects</dt><dd>{relationships.projectIds.length === 0 ? 'none' : relationships.projectIds.join(', ')}</dd>
        <dt>Cycle</dt><dd>{relationships.cycleId ?? 'none'}</dd>
        <dt>Depends on</dt><dd>{relationships.dependsOn.length === 0 ? 'none' : relationships.dependsOn.join(', ')}</dd>
        <dt>Duplicate of</dt><dd>{relationships.duplicateOf ?? 'none'}</dd>
        <dt>Superseded by</dt><dd>{relationships.supersededBy ?? 'none'}</dd>
      </dl>
      {relationships.dependencies.length !== 0 && (
        <ul aria-label="Typed dependency edges">
          {relationships.dependencies.map((edge) => (
            <li key={edge.edgeId}><code>{edge.edgeId}</code>: {edge.source} {edge.type} {edge.target}</li>
          ))}
        </ul>
      )}
    </section>
  )
}
