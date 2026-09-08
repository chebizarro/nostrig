import type { AdminSnapshot } from '../../domain/entities/admin-types'

/** Read-only projection of signed identity state. It never offers authentication or grant controls. */
export function IdentityPanel({ snapshot }: { snapshot: AdminSnapshot }) {
  if (!snapshot.viewer.canViewIdentity) return <section aria-labelledby="identity-heading"><h3 id="identity-heading">Enterprise identity</h3><p>Identity status is visible only to the repository owner.</p></section>
  const authority = snapshot.identity.authority
  return <section aria-labelledby="identity-heading">
    <h3 id="identity-heading">Enterprise identity</h3>
    <p><strong>Identity bindings identify external subjects; signed grants alone authorize access.</strong></p>
    {authority === null ? <p>No current signed identity authority observed.</p> : <>
      <dl>
        <dt>Identity authority pubkey</dt><dd><code>{authority.authorityPubkey}</code></dd>
        <dt>Allowed OIDC issuers</dt><dd>{authority.issuerCount}</dd>
        <dt>Allowed SAML issuers</dt><dd>{authority.samlIssuerCount}</dd>
        <dt>SCIM mapping</dt><dd>{authority.scimConfigured ? 'configured in signed state' : 'not configured'}</dd>
        <dt>Authority event</dt><dd><code>{authority.sourceEventId}</code></dd>
      </dl>
      <p><strong>{snapshot.identity.bindings.count}</strong> observed identity bindings</p>
      {snapshot.identity.bindings.count === 0 ? <p>No materialized bindings observed.</p> : <table><thead><tr><th>State</th><th>Issuer</th><th>Pubkey</th><th>Binding event</th></tr></thead><tbody>{snapshot.identity.bindings.rows.map((binding) => <tr key={binding.sourceEventId}><td>{binding.state}</td><td>{binding.issuer}</td><td><code>{binding.pubkey}</code></td><td><code>{binding.sourceEventId}</code></td></tr>)}</tbody></table>}
    </>}
  </section>
}
