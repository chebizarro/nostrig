import { expect, test, type Page } from '@playwright/test'
import { bytesToHex } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { nip44 } from 'nostr-tools'
import { computeEventId } from '../src/domain/nostr/serialize'
import { ZERO_HEX_128, ZERO_HEX_64 } from '../src/domain/wire/nostr-event'
import {
  LIVE_RELAY_URL,
  LiveCoordinator,
  publishToRelay,
  relayReachable,
  seedCheckpoint,
} from './support/live-relay'
import { REPOSITORY } from '../src/test/relay-fixtures'

/**
 * The live seam: a real relay, real signatures, a real browser.
 *
 * What this proves is the part only a browser can prove -- that the whole wire
 * path works from a page with nothing but relays: discover a repository,
 * signature-verify and materialize it, sign a command with the caller's own
 * key, wrap it to a coordinator, publish it, and correlate the wrapped answer
 * that comes back stamped into the past.
 *
 * What it deliberately does not do is re-run `manifest serve`. The Go
 * acceptance suite owns the coordinator's handler semantics, and a browser test
 * that reimplemented that ceremony would prove less while breaking more. The
 * coordinator here is a real Nostr peer with a real key that really opens the
 * envelope and really answers; it is not the real handler, and this is not a
 * substitute for `make acceptance-live`.
 *
 * If the relay is not running, the test skips loudly. A skipped live tier is
 * never reported as passed.
 */
const CALLER_SECRET = new Uint8Array(32).fill(37)
const CALLER_PUBKEY = bytesToHex(schnorr.getPublicKey(CALLER_SECRET))
const TASK_ID = 'task-live-1'

/**
 * Installs a NIP-07 provider whose key lives in Node, not in the page.
 *
 * That separation is the property the whole design depends on: the application
 * can ask for a signature and cannot produce one. Playwright's exposed
 * functions model an extension's boundary exactly.
 */
async function installSigner(page: Page): Promise<void> {
  await page.exposeFunction('__signEvent', (raw: string) => {
    const event = JSON.parse(raw) as {
      kind: number
      created_at: number
      tags: string[][]
      content: string
    }
    const unsigned = {
      kind: event.kind,
      id: ZERO_HEX_64,
      pubkey: CALLER_PUBKEY,
      created_at: event.created_at,
      tags: event.tags,
      content: event.content,
      sig: ZERO_HEX_128,
    }
    const id = computeEventId(unsigned)
    return JSON.stringify({ ...unsigned, id, sig: bytesToHex(schnorr.sign(id, CALLER_SECRET)) })
  })
  await page.exposeFunction('__nip44Encrypt', (peer: string, plaintext: string) =>
    nip44.encrypt(plaintext, nip44.getConversationKey(CALLER_SECRET, peer)),
  )
  await page.exposeFunction('__nip44Decrypt', (peer: string, ciphertext: string) =>
    nip44.decrypt(ciphertext, nip44.getConversationKey(CALLER_SECRET, peer)),
  )
  await page.addInitScript((pubkey: string) => {
    const bridge = window as unknown as {
      __signEvent(raw: string): Promise<string>
      __nip44Encrypt(peer: string, plaintext: string): Promise<string>
      __nip44Decrypt(peer: string, ciphertext: string): Promise<string>
      nostr?: unknown
    }
    bridge.nostr = {
      getPublicKey: async () => pubkey,
      signEvent: async (event: unknown) => JSON.parse(await bridge.__signEvent(JSON.stringify(event))),
      nip44: {
        encrypt: (peer: string, plaintext: string) => bridge.__nip44Encrypt(peer, plaintext),
        decrypt: (peer: string, ciphertext: string) => bridge.__nip44Decrypt(peer, ciphertext),
      },
    }
  }, CALLER_PUBKEY)
}

test.describe('against a live relay', () => {
  let coordinator: LiveCoordinator

  test.beforeAll(async () => {
    const reachable = await relayReachable()
    test.skip(
      !reachable,
      `no relay at ${LIVE_RELAY_URL}; start one with: docker run -d --rm -p 18080:8080 scsibug/nostr-rs-relay:0.9.0`,
    )
    coordinator = new LiveCoordinator()
    await coordinator.start()
    await publishToRelay(LIVE_RELAY_URL, seedCheckpoint(TASK_ID, Math.floor(Date.now() / 1000) - 60))
  })

  test.afterAll(() => coordinator?.stop())

  async function configure(page: Page): Promise<void> {
    await page.goto('/settings')
    await page.getByRole('tab', { name: 'Relays and coordinator' }).click()
    await page.getByTestId('repository-input').fill(REPOSITORY)
    await page.getByTestId('relays-input').fill(LIVE_RELAY_URL)
    await page.getByTestId('coordinator-input').fill(coordinator.pubkey)
    await page.getByTestId('save-settings').click()
    await expect(page.getByTestId('repository-status')).toHaveText(REPOSITORY)
  }

  test('discovers and materializes a repository from a real relay', async ({ page }) => {
    await configure(page)
    await page.getByTestId('sync').click()
    await page.getByRole('link', { name: 'tasks' }).click()

    // Published above, fetched over a real socket, signature-verified and
    // materialized entirely in the browser.
    await expect(page.getByTestId('task-row')).toContainText(TASK_ID, { timeout: 20_000 })
    await expect(page.getByTestId('coverage').first()).toHaveAttribute('data-coverage', 'complete')

    await page.getByTestId('task-row').click()
    const task = page.getByRole('region', { name: `task ${TASK_ID}` })
    await expect(task).toContainText(TASK_ID)
    // Honest about what it read: state at a checkpoint frontier.
    await expect(task).toContainText('bounded incomplete')
  })

  test('signs, wraps, publishes, and correlates a command with a real signer', async ({ page }) => {
    await installSigner(page)
    await configure(page)

    await page.getByRole('link', { name: 'Settings' }).click()
    await page.getByRole('tab', { name: 'Identity and signer' }).click()
    await page.getByTestId('connect-nip07').click()
    await expect(page.getByTestId('signer-identity')).toContainText(CALLER_PUBKEY.slice(0, 8))

    await page.getByTestId('sync').click()
    await page.getByRole('link', { name: 'tasks' }).click()
    await expect(page.getByTestId('task-row')).toContainText(TASK_ID, { timeout: 20_000 })
    await page.getByTestId('task-row').click()

    await page.getByTestId('comment-body').fill('a comment signed in the browser')
    await page.getByTestId('comment-submit').click()

    // The command was built as the CLI builds it, sealed by the out-of-page
    // signer, wrapped under an ephemeral key, published to the real relay, and
    // the coordinator's answer -- stamped eleven hours into the past -- was
    // found and correlated.
    await expect(page.getByTestId('mutation-outcome')).toContainText('acknowledged', {
      timeout: 30_000,
    })

    await page.getByRole('link', { name: 'outbox' }).click()
    const row = page.getByTestId('queue-row').first()
    await expect(row).toHaveAttribute('data-state', 'published')
    // Acknowledged is not materialized: nothing new has been observed here.
    await expect(row).toContainText('not yet proven here')
  })
})
