import type { AdminSnapshot } from '../../domain/entities/admin-types'

export function HierarchyPanel({ snapshot }: { snapshot: AdminSnapshot }) {
  return <section aria-labelledby="hierarchy-heading">
    <h3 id="hierarchy-heading">Organizations and teams</h3>
    <p><strong>{snapshot.organizations.count}</strong> visible organizations · <strong>{snapshot.teams.count}</strong> visible teams</p>
    <table><caption>Signed collaboration hierarchy</caption><thead><tr><th scope="col">Organization</th><th scope="col">Team</th><th scope="col">Visibility</th></tr></thead>
      <tbody>{snapshot.organizations.rows.flatMap((organization) => {
        const teams = snapshot.teams.rows.filter((team) => team.organization === organization.coordinate)
        return teams.length === 0
          ? [<tr key={organization.coordinate}><th scope="row">{organization.displayName}</th><td>—</td><td>{organization.visibility}</td></tr>]
          : teams.map((team) => <tr key={team.coordinate}><th scope="row">{organization.displayName}</th><td>{team.displayName}</td><td>{team.visibility}</td></tr>)
      })}</tbody>
    </table>
  </section>
}
