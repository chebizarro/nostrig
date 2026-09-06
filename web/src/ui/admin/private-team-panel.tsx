import type { AdminSnapshot } from '../../domain/entities/admin-types'

export function PrivateTeamPanel({ snapshot }: { snapshot: AdminSnapshot }) {
  const privateTeams = new Set(snapshot.teams.rows.filter((team) => team.visibility === 'private').map((team) => team.coordinate))
  const active = snapshot.grants.rows.filter((grant) => grant.state === 'active' && privateTeams.has(grant.team))
  return <section aria-labelledby="private-teams-heading">
    <h3 id="private-teams-heading">Private teams</h3>
    <p data-private-team-privacy>Private team metadata remains visible on public relays. Content encryption is Phase 2 PARTIAL; this panel does not claim that unencrypted content is private.</p>
    <p>Creation and membership changes use the existing typed CLI team/grant operations and grouped epoch rotation plus key distribution workflow. This browser refuses partial private-team membership mutations.</p>
    <h4>Materialized grant evidence</h4>
    <p>Active signed grant rows at generation <code>{snapshot.generationId}</code>; each row cites its grant frontier and source event. This evidence table is not the effective-reader audit: use <code>manifest team audit</code>, which also checks expiry, method scope, completeness, and pending epoch rotation.</p>
    <table><caption>Signed grant evidence, not an effective-reader claim</caption><thead><tr><th>Principal</th><th>Team</th><th>Projects</th><th>Tasks</th><th>Evidence</th></tr></thead>
      <tbody>{active.map((grant) => <tr key={grant.coordinate}><td><code>{grant.principal.slice(0, 12)}…</code></td><td><code>{grant.team}</code></td><td>{(grant.projectScopes ?? []).join(', ') || '—'}</td><td>{(grant.taskScopes ?? []).join(', ') || '—'}</td><td><code>{grant.frontier.join(', ') || grant.sourceEventId}</code></td></tr>)}</tbody>
    </table>
  </section>
}
