import { expect, test, type BrowserContext, type Page } from '@playwright/test'
import {
  REALTIME_CHECKPOINT,
  REALTIME_REVISION,
  REALTIME_DIGEST,
  REALTIME_MEMBER,
  REALTIME_ORIGIN,
  REALTIME_RELAY,
  REALTIME_REPOSITORY,
  RealtimeRelayControl,
  type RealtimeSignerMode,
} from './support/realtime-relay'

async function denyNonRelayNetwork(context: BrowserContext, forbidden: string[]): Promise<void> {
  await context.route('**/*', async (route) => {
    const url = new URL(route.request().url())
    if (url.origin !== REALTIME_ORIGIN) {
      forbidden.push(route.request().url())
      await route.abort('blockedbyclient')
      return
    }
    await route.continue()
  })
}

async function connect(page: Page, mode: RealtimeSignerMode, pubkey: string): Promise<void> {
  await page.goto('/settings/identity')
  if (mode === 'nip07') await page.getByTestId('connect-nip07').click()
  else {
    await page.getByTestId('bunker-input').fill(`bunker://${pubkey}?relay=${encodeURIComponent(REALTIME_RELAY)}&secret=session-only`)
    await page.getByTestId('connect-nip46').click()
  }
  await expect(page.getByTestId('signer-identity')).toBeVisible()
}

async function visit(page: Page, path: string): Promise<void> {
  await page.evaluate((next) => { history.pushState(null, '', next); dispatchEvent(new PopStateEvent('popstate')) }, path)
  await expect(page.locator('[data-route-heading]')).toBeVisible()
}

async function seedTaskCAS(page: Page): Promise<void> {
  await page.waitForFunction(async () => (await indexedDB.databases()).some((database) => database.name === 'manifest-web'))
  await page.evaluate(({ repository, source, base, digest }) => new Promise<void>((resolve, reject) => {
    const request = indexedDB.open('manifest-web')
    request.onerror = () => reject(request.error)
    request.onsuccess = () => {
      const db = request.result
      const transaction = db.transaction('projection_tasks', 'readwrite')
      // `compatibilityRevision` is what `MutationService.baseRevision` reads,
      // and it must match the board task's `baseRevision` or the move is
      // refused as planned-against-a-revision-that-moved.
      transaction.objectStore('projection_tasks').put({
        repository, taskId: 'task-1', sourceEventId: source,
        compatibilityRevision: base,
        // A board move writes `status` and `workflow_state_id`, both V3-only, so
        // the service also cites the strict-V3 base from `evidence`. A record
        // without it exercises no CAS at all.
        evidence: { frontierDigest: digest },
      })
      transaction.oncomplete = () => { db.close(); resolve() }
      transaction.onerror = () => reject(transaction.error)
    }
  }), { repository: REALTIME_REPOSITORY, source: REALTIME_CHECKPOINT, base: REALTIME_REVISION, digest: REALTIME_DIGEST })
}

async function queueId(page: Page): Promise<string> {
  return page.evaluate(() => new Promise<string>((resolve, reject) => {
    const request = indexedDB.open('manifest-web')
    request.onerror = () => reject(request.error)
    request.onsuccess = () => {
      const db = request.result
      const transaction = db.transaction('mutation_queue', 'readonly')
      const rows = transaction.objectStore('mutation_queue').getAll()
      rows.onsuccess = () => { db.close(); resolve(rows.result[0]?.queueId ?? '') }
      rows.onerror = () => reject(rows.error)
    }
  }))
}

for (const signerMode of ['nip07', 'nip46'] as const) {
  test(`relay-only realtime collaboration with two fresh contexts and ${signerMode}`, async ({ browser }) => {
    test.setTimeout(45_000)
    const relay = new RealtimeRelayControl()
    const forbidden: string[] = []
    const contextA = await browser.newContext()
    const contextB = await browser.newContext()
    await denyNonRelayNetwork(contextA, forbidden)
    await denyNonRelayNetwork(contextB, forbidden)
    const pageA = await contextA.newPage()
    const pageB = await contextB.newPage()
    await relay.install(pageA, 'a', signerMode)
    await relay.install(pageB, 'b', signerMode)

    try {
      await connect(pageA, signerMode, 'a'.repeat(64))
      await connect(pageB, signerMode, REALTIME_MEMBER)
      await visit(pageA, '/tasks/task-1')
      await visit(pageB, '/tasks/task-1')

      // Recipient-addressed presence is volatile and never changes task facts.
      await pageA.getByRole('checkbox', { name: 'Share when I am viewing or typing' }).check()
      await expect.poll(() => pageA.evaluate(() => (window as any).__realtime.presencePublishes)).toBeGreaterThan(0)
      await relay.ephemeralFanOut('a', 'b', 'viewing', 1)
      await visit(pageB, '/tasks')
      await visit(pageB, '/tasks/task-1')
      await expect(pageB.getByRole('list', { name: 'People on this task' })).toContainText('aaaaaaaa…aaaa is viewing this task')
      expect(relay.deliveries.at(-1)?.recipients).toEqual([REALTIME_MEMBER])
      await relay.expireEphemerals('b')
      await visit(pageB, '/tasks')
      await visit(pageB, '/tasks/task-1')
      await expect(pageB.getByRole('list', { name: 'People on this task' })).toBeEmpty()

      await relay.refuseSigning('a')
      await pageA.getByTestId('comment-body').fill('typing triggers a refused presence signature')
      await expect(pageA.getByRole('checkbox', { name: 'Share when I am viewing or typing' })).not.toBeChecked()
      await expect(pageA.getByText(/Presence sharing stopped:/)).toBeVisible()

      // Disconnect retains the logical digest and leaves UI evidence stale until replacement EOSE.
      const before = await relay.state('b')
      await relay.forceDisconnect('b')
      await relay.reconnectWithDelayedEOSE('b')
      await relay.reorderedReplay('b', ['1'.repeat(64), '1'.repeat(64)])
      await visit(pageB, '/tasks')
      await expect(pageB.getByTestId('coverage')).toHaveAttribute('data-coverage', 'bounded_incomplete')
      await expect(pageB.getByText('Recovered exactly once')).toHaveCount(0)
      const during = await relay.state('b')
      expect(during.digest).toBe(before.digest)
      expect(during.digest).toBe(REALTIME_DIGEST)
      expect(during.health.activeFilterDigests).toEqual([REALTIME_DIGEST])
      await relay.releaseEOSE('b')
      await visit(pageB, '/tasks/task-1')
      await visit(pageB, '/tasks')
      await expect(pageB.getByTestId('coverage')).toHaveAttribute('data-coverage', 'complete')
      await expect(pageB.getByText('Recovered exactly once')).toBeVisible()
      expect((await relay.state('b')).foldCount).toBe(1)

      // Relay ACK changes only the ghost wording. Counts and the authoritative card stay put.
      await relay.allowSigning('a')
      await seedTaskCAS(pageA)
      await visit(pageA, '/board')
      await pageA.getByRole('button', { name: 'Move task-1' }).click()
      await pageA.getByRole('button', { name: 'Sign move' }).click()
      await expect(pageA.getByTestId('board-move-ghost')).toContainText('NON-COUNTING')
      await expect(pageA.getByTestId('task-card')).toContainText('still shown in its observed column')
      expect(await pageA.getByTestId('board-count').allTextContents()).toEqual(['1 task', '0 tasks'])
      const id = await queueId(pageA)
      expect(id).not.toBe('')
      await relay.acknowledgeBoardMove('a', id)
      await visit(pageA, '/tasks')
      await visit(pageA, '/board')
      await expect(pageA.getByTestId('board-move-ghost')).toContainText('Acknowledged; awaiting local observation')
      expect(await pageA.getByTestId('board-count').allTextContents()).toEqual(['1 task', '0 tasks'])
      await relay.materializeBoardMove('a')
      await visit(pageA, '/tasks')
      await visit(pageA, '/board')
      await expect(pageA.getByTestId('board-move-ghost')).toHaveCount(0)
      expect(await pageA.getByTestId('board-count').allTextContents()).toEqual(['0 tasks', '1 task'])
      await expect(pageA.getByRole('heading', { name: 'Doing' }).locator('..')).toContainText('Realtime task')

      expect(forbidden).toEqual([])
      expect((await relay.state('a')).socketUrls).toEqual([REALTIME_RELAY])
      expect((await relay.state('b')).socketUrls).toEqual([REALTIME_RELAY])
    } finally {
      await contextA.close()
      await contextB.close()
    }
  })
}
