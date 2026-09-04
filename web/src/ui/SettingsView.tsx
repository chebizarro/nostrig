import { useState } from 'preact/hooks'
import { shortPubkey, type Signer } from '../domain/auth/signer'
import { settingsToDraft, type Settings, type SettingsDraft } from '../domain/config/settings'
import { CANONICAL_FLEET_RELAYS } from '../domain/relay/relays'

/**
 * Configuration and identity.
 *
 * There is no default repository. A relay-only peer that guessed one would be
 * reading somebody's project unasked, so the app stays explicitly unconfigured
 * until an operator names one. The relay set *does* default, to the fleet's
 * canonical relays, because those are policy rather than preference.
 *
 * The signer connects here and stays in the window. The Worker is told the
 * caller's public key and never anything that could produce a signature.
 */
export function SettingsView({
  settings,
  signer,
  error,
  signerError,
  onSave,
  onConnectNip07,
  onConnectNip46,
  onDisconnect,
}: {
  settings: Settings
  signer: Signer | null
  error: string | null
  signerError: string | null
  onSave: (draft: SettingsDraft) => void
  onConnectNip07: () => void
  onConnectNip46: (uri: string) => void
  onDisconnect: () => void
}) {
  const [draft, setDraft] = useState<SettingsDraft>(() => settingsToDraft(settings))
  const [bunkerUri, setBunkerUri] = useState('')

  return (
    <section aria-labelledby="settings-heading">
      <h2 id="settings-heading">Settings</h2>

      <form
        onSubmit={(event) => {
          event.preventDefault()
          onSave(draft)
        }}
      >
        <fieldset>
          <legend>Repository</legend>
          <label>
            Repository coordinate
            <input
              type="text"
              name="repository"
              data-testid="repository-input"
              value={draft.repository}
              placeholder="30617:&lt;owner-pubkey&gt;:&lt;repo&gt;"
              onInput={(event) =>
                setDraft({ ...draft, repository: (event.target as HTMLInputElement).value })
              }
            />
          </label>
          <p class="notice">
            There is no default. Nothing is read until you name the repository you want.
          </p>
        </fieldset>

        <fieldset>
          <legend>Relays</legend>
          <label>
            One per line
            <textarea
              name="relays"
              data-testid="relays-input"
              rows={4}
              value={draft.relays}
              onInput={(event) =>
                setDraft({ ...draft, relays: (event.target as HTMLTextAreaElement).value })
              }
            />
          </label>
          <p class="notice">
            Defaults to the fleet: {CANONICAL_FLEET_RELAYS.join(', ')}. Duplicates are merged; a
            relay counted twice would look like corroboration from two.
          </p>
          <label>
            <input
              type="checkbox"
              name="allowInsecureRelays"
              data-testid="allow-insecure"
              checked={draft.allowInsecureRelays}
              onChange={(event) =>
                setDraft({
                  ...draft,
                  allowInsecureRelays: (event.target as HTMLInputElement).checked,
                })
              }
            />
            Allow a plaintext ws:// relay (local development only)
          </label>
        </fieldset>

        <fieldset>
          <legend>Coordinator</legend>
          <label>
            Coordinator public key (optional)
            <input
              type="text"
              name="coordinator"
              data-testid="coordinator-input"
              value={draft.coordinator}
              onInput={(event) =>
                setDraft({ ...draft, coordinator: (event.target as HTMLInputElement).value })
              }
            />
          </label>
          <p class="notice">Where caller-signed commands will be addressed. Reads never use it.</p>
        </fieldset>

        {error !== null && (
          <p class="error" role="alert" data-testid="settings-error">
            {error}
          </p>
        )}
        <button type="submit" data-testid="save-settings">
          Save and connect
        </button>
      </form>

      <fieldset>
        <legend>Signing identity</legend>
        {signer === null ? (
          <>
            <p class="notice">
              Reading public state needs no identity. The inbox does, because it is addressed to a
              recipient.
            </p>
            <button type="button" data-testid="connect-nip07" onClick={onConnectNip07}>
              Connect browser extension (NIP-07)
            </button>
            <label>
              Remote signer (NIP-46)
              <input
                type="text"
                name="bunker"
                data-testid="bunker-input"
                value={bunkerUri}
                placeholder="bunker://…"
                onInput={(event) => setBunkerUri((event.target as HTMLInputElement).value)}
              />
            </label>
            <button
              type="button"
              data-testid="connect-nip46"
              onClick={() => onConnectNip46(bunkerUri)}
            >
              Connect remote signer
            </button>
          </>
        ) : (
          <p data-testid="signer-identity">
            Signed in as <code>{shortPubkey(signer.pubkey)}</code> via {signer.label} (
            {signer.kind}).{' '}
            <button type="button" data-testid="disconnect-signer" onClick={onDisconnect}>
              Disconnect
            </button>
          </p>
        )}
        {signerError !== null && (
          <p class="error" role="alert" data-testid="signer-error">
            {signerError}
          </p>
        )}
      </fieldset>
    </section>
  )
}
