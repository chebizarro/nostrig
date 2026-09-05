import { useRef, useState } from 'preact/hooks'
import { shortPubkey, type Signer } from '../app/identity-client'
import {
  CANONICAL_FLEET_RELAYS,
  settingsToDraft,
  type Settings,
  type SettingsDraft,
} from '../app/settings-client'
import { SETTINGS_SECTIONS, type SettingsSection } from '../app/route-sections'
import type { ApplicationShellState } from '../app/pwa'
import type { FreshnessEvidence, QueueEntrySummary, RelayHealthView, StorageDiagnostics, StorageResetMode } from '../app/view-models'
import { EvidencePanel } from './Evidence'

const LABELS: Record<SettingsSection, string> = {
  identity: 'Identity and signer', connection: 'Relays and coordinator', evidence: 'Sync evidence',
  appearance: 'Appearance', storage: 'Local storage', 'service-worker': 'Application shell', queue: 'Queue diagnostics',
}

export function SettingsView({ settings, section = 'identity', signer, error, signerError, evidence,
  diagnostics, queue, relayHealth, shellState, status, onNavigate, onSave, onConnectNip07, onConnectNip46,
  onDisconnect, onExport, onReset, onApplyUpdate }: {
  settings: Settings
  section?: SettingsSection
  signer: Signer | null
  error: string | null
  signerError: string | null
  evidence: FreshnessEvidence
  diagnostics: StorageDiagnostics | null
  queue: readonly QueueEntrySummary[]
  relayHealth: readonly RelayHealthView[]
  shellState: ApplicationShellState
  status: string | null
  onNavigate: (section: SettingsSection) => void
  onSave: (draft: SettingsDraft) => void
  onConnectNip07: () => void
  onConnectNip46: (uri: string) => void
  onDisconnect: () => void
  onExport: () => void
  onReset: (mode: StorageResetMode) => void
  onApplyUpdate: () => void
}) {
  const [draft, setDraft] = useState<SettingsDraft>(() => settingsToDraft(settings))
  const [confirm, setConfirm] = useState<StorageResetMode | null>(null)
  const bunker = useRef<HTMLInputElement>(null)
  const active = SETTINGS_SECTIONS.includes(section) ? section : 'identity'
  const save = () => onSave(draft)

  return <section aria-labelledby="settings-heading">
    <h2 id="settings-heading" data-route-heading>Settings</h2>
    <p class="notice">These are local client preferences. Repository authority comes only from signed policy and grants observed from relays.</p>
    <div role="tablist" aria-label="Settings sections" class="filter-bar" onKeyDown={(event) => {
      if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return
      event.preventDefault()
      const index = SETTINGS_SECTIONS.indexOf(active)
      const next = SETTINGS_SECTIONS[(index + (event.key === 'ArrowRight' ? 1 : -1) + SETTINGS_SECTIONS.length) % SETTINGS_SECTIONS.length]!
      onNavigate(next)
      requestAnimationFrame(() => document.querySelector<HTMLElement>(`[data-settings-tab="${next}"]`)?.focus())
    }}>
      {SETTINGS_SECTIONS.map((value) => <button type="button" role="tab" data-settings-tab={value}
        aria-selected={active === value} tabIndex={active === value ? 0 : -1} onClick={() => onNavigate(value)}>{LABELS[value]}</button>)}
    </div>

    <div role="tabpanel" aria-label={LABELS[active]}>
      {active === 'identity' && <fieldset><legend>Identity and signer</legend>
        <label>Signer mode <select value={draft.signerMode} onChange={(event) => setDraft({ ...draft, signerMode: (event.target as HTMLSelectElement).value as SettingsDraft['signerMode'] })}>
          <option value="read-only">Read only</option><option value="nip07">Browser extension (NIP-07)</option><option value="nip46">Remote signer (NIP-46)</option>
        </select></label>
        {signer === null ? <>
          <button type="button" data-testid="connect-nip07" onClick={onConnectNip07}>Connect browser extension</button>
          <label>Remote signer bunker URL <input ref={bunker} type="password" name="bunker" data-testid="bunker-input" defaultValue={settings.nip46BunkerUrl ?? ''}
            autoComplete="off" onBlur={(event) => { const value = (event.target as HTMLInputElement).value; setDraft({ ...draft, nip46BunkerUrl: value.includes('secret=') ? '' : value }) }} /></label>
          <button type="button" data-testid="connect-nip46" onClick={() => { const value = bunker.current?.value ?? ''; onConnectNip46(value); if (bunker.current) bunker.current.value = '' }}>Connect remote signer</button>
        </> : <p data-testid="signer-identity">Signed in as <code>{shortPubkey(signer.pubkey)}</code> via {signer.label} ({signer.kind}). <button type="button" data-testid="disconnect-signer" onClick={onDisconnect}>Disconnect</button></p>}
        <button type="button" onClick={save}>Save identity preference</button>
      </fieldset>}

      {active === 'connection' && <fieldset><legend>Relay and coordinator configuration</legend>
        <label>Repository coordinate <input name="repository" data-testid="repository-input" value={draft.repository} onInput={(event) => setDraft({ ...draft, repository: (event.target as HTMLInputElement).value })} /></label>
        <label>Relays, one per line <textarea name="relays" data-testid="relays-input" rows={4} value={draft.relays} onInput={(event) => setDraft({ ...draft, relays: (event.target as HTMLTextAreaElement).value })} /></label>
        <p class="notice">Defaults: {CANONICAL_FLEET_RELAYS.join(', ')}. Production requires wss://; plaintext is accepted only for loopback test/dev relays.</p>
        <label>Coordinator public key <input name="coordinator" data-testid="coordinator-input" value={draft.coordinator} onInput={(event) => setDraft({ ...draft, coordinator: (event.target as HTMLInputElement).value })} /></label>
        <button type="button" data-testid="save-settings" onClick={save}>Save and reconnect</button>
      </fieldset>}

      {active === 'evidence' && <section aria-labelledby="evidence-settings-heading"><h3 id="evidence-settings-heading">Sync evidence</h3>
        <label>Consider evidence stale after seconds <input type="number" min="30" max="86400" value={draft.staleAfterSeconds} onInput={(event) => setDraft({ ...draft, staleAfterSeconds: (event.target as HTMLInputElement).value })} /></label>
        <button type="button" onClick={save}>Save evidence threshold</button><EvidencePanel evidence={evidence} subject="repository synchronization" />
        <section aria-labelledby="relay-health-heading"><h4 id="relay-health-heading">Relay socket health</h4>
          <p>Connected describes only the socket. Repository completeness, staleness, and gaps are reported by sync evidence above.</p>
          {relayHealth.length === 0 ? <p>No relay socket health is available.</p> : <ul class="relay-health-list">
            {relayHealth.map((relay) => <li key={relay.relay}><details><summary><code>{relay.relay}</code>: {relay.phase === 'subscribed' ? 'connected' : relay.phase}</summary>
              <dl><dt>Reconnect attempt</dt><dd>{relay.attempt}</dd><dt>Next attempt</dt><dd>{relay.nextAttemptAt === null ? 'not scheduled' : new Date(relay.nextAttemptAt).toISOString()}</dd>
                <dt>Last message</dt><dd>{relay.lastMessageAt === null ? 'none' : new Date(relay.lastMessageAt).toISOString()}</dd><dt>Last EOSE</dt><dd>{relay.lastEOSEAt === null ? 'none' : new Date(relay.lastEOSEAt).toISOString()}</dd>
                <dt>Active filter digests</dt><dd>{relay.activeFilterDigests.length === 0 ? 'none' : relay.activeFilterDigests.join(', ')}</dd><dt>Settled filter digests</dt><dd>{relay.settledFilterDigests.length === 0 ? 'none' : relay.settledFilterDigests.join(', ')}</dd>
                <dt>Open gap codes</dt><dd>{relay.openGapCodes.length === 0 ? 'none' : relay.openGapCodes.join(', ')}</dd><dt>Last error code</dt><dd>{relay.lastErrorCode ?? 'none'}</dd></dl>
            </details></li>)}
          </ul>}
        </section>
      </section>}

      {active === 'appearance' && <fieldset><legend>Appearance</legend>
        <label>Theme <select value={draft.theme} onChange={(event) => setDraft({ ...draft, theme: (event.target as HTMLSelectElement).value as SettingsDraft['theme'] })}><option value="system">System</option><option value="light">Light</option><option value="dark">Dark</option></select></label>
        <label><input type="checkbox" checked={draft.reducedMotion} onChange={(event) => setDraft({ ...draft, reducedMotion: (event.target as HTMLInputElement).checked })} /> Reduce motion</label>
        <button type="button" onClick={save}>Save appearance</button>
      </fieldset>}

      {active === 'storage' && <section aria-labelledby="storage-settings-heading"><h3 id="storage-settings-heading">Local storage</h3>
        <p>Verified raw events are retained evidence. Task and entity projections are disposable and rebuildable. The signed mutation queue is durable and is preserved unless all local data is explicitly deleted.</p>
        {diagnostics === null ? <p>Storage usage unavailable.</p> : <dl><dt>Verified raw events</dt><dd>{diagnostics.rawEvents}</dd><dt>Disposable projections</dt><dd>{diagnostics.taskProjections + diagnostics.entityProjections}</dd><dt>Signed queue entries</dt><dd>{diagnostics.queue}</dd></dl>}
        <button type="button" onClick={onExport}>Export redacted diagnostics</button>{' '}
        <button type="button" onClick={() => setConfirm('projections')}>Reset disposable projections</button>{' '}
        <button type="button" onClick={() => setConfirm('observed-evidence')}>Delete verified raw evidence</button>{' '}
        <button type="button" onClick={() => setConfirm('all-local-data')}>Delete all local data</button>
      </section>}

      {active === 'service-worker' && <section aria-labelledby="shell-settings-heading"><h3 id="shell-settings-heading">Application shell</h3>
        <p role="status">State: {shellState.lifecycle}. {shellState.offline ? 'Browser is offline.' : 'Browser is online.'}</p>
        <p>The service worker caches static shell assets only. It never upgrades or caches relay evidence.</p>
        {shellState.lifecycle === 'update-available' && <button type="button" onClick={onApplyUpdate}>Apply shell update</button>}
      </section>}

      {active === 'queue' && <section aria-labelledby="queue-settings-heading"><h3 id="queue-settings-heading">Queue diagnostics</h3>
        <p>{queue.length} redacted caller-signed queue {queue.length === 1 ? 'entry' : 'entries'}.</p>
        <ul>{queue.map((entry) => <li key={entry.queueId}>{entry.cliOperation}: {entry.state}</li>)}</ul><a href="/outbox">Open outbox controls</a>
      </section>}
    </div>
    {error !== null && <p class="error" role="alert" data-testid="settings-error">{error}</p>}
    {signerError !== null && <p class="error" role="alert" data-testid="signer-error">{signerError}</p>}
    {status !== null && <p role="status">{status}</p>}
    {confirm !== null && <div role="dialog" aria-modal="true" aria-labelledby="reset-title" onKeyDown={(event) => { if (event.key === 'Escape') setConfirm(null) }}>
      <h3 id="reset-title">Confirm local data reset</h3><p>{confirm === 'projections' ? 'Delete and rebuild disposable projections from verified raw events. Signed queue entries are preserved.' : confirm === 'observed-evidence' ? 'Delete verified raw events, coverage, inbox metadata, and projections. Signed queue entries are preserved.' : 'Delete verified raw events, projections, inbox metadata, and the durable signed queue. The cached static shell remains.'}</p>
      <button type="button" autoFocus onClick={() => setConfirm(null)}>Cancel</button> <button type="button" onClick={() => { const mode = confirm; setConfirm(null); onReset(mode) }}>Confirm reset</button>
    </div>}
  </section>
}
