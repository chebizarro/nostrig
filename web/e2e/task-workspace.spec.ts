import { expect, test } from '@playwright/test'

const pubkey = 'a'.repeat(64)
const checkpoint = 'c'.repeat(64)
/**
 * The compare-and-swap base, deliberately NOT equal to the checkpoint event id.
 *
 * They are different names for different things (nostrig-mdop): the checkpoint
 * event id says which delivery this view was built from, and the base revision
 * names the task revision the coordinator's CAS actually speaks. A fixture that
 * set them to the same value would still pass if the two were conflated again,
 * which is exactly the regression that broke this spec.
 */
const revision = '9'.repeat(64)
const repository = `30617:${pubkey}:workspace-e2e`

const evidence = {
  coverage: 'complete', reasons: [], relays: ['wss://relay.invalid'], relaysAnswering: ['wss://relay.invalid'],
  filterDigests: ['f'.repeat(64)], lastSuccessAt: 1, highWaterCreatedAt: 1,
}

const workspace = {
  generationId: `${checkpoint}:generation`, checkpointEventId: checkpoint, baseRevision: revision,
  stateInfo: { completeness: 'complete', applied_count: 2, pending_count: 0, rejected_count: 0 },
  frontier: ['1'.repeat(64)],
  conflicts: [{
    kind: 'scalar', field: 'title',
    winner: { event_id: '1'.repeat(64), signer: pubkey, created_at: 10, operation: 'field/set' },
    loser: { event_id: '2'.repeat(64), signer: 'b'.repeat(64), created_at: 10, operation: 'field/set' },
    winner_value: 'Certified winner', loser_value: 'Retained loser',
  }],
  timeline: [], historyBeforeCheckpointAvailable: true,
  relationships: { parentId: null, projectIds: [], cycleId: null, dependsOn: [], dependencies: [], duplicateOf: null, supersededBy: null },
  evidence,
  task: {
    taskId: 'task-1', title: 'Certified winner', displayLabel: 'task-1', aliasStanding: 'canonical',
    otherAliases: [], status: 'open', statusCategory: 'unstarted', assignee: null, state: {},
  },
}

test('signs a conflict resolution but retains projected state until local materialization', async ({ page }) => {
  await page.addInitScript(({ settings, qualifiedWorkspace, signerPubkey }) => {
    localStorage.setItem('manifest.web.settings.v2', JSON.stringify(settings))
    ;(window as unknown as { __signCount: number }).__signCount = 0

    class QualifiedWorker {
      private listeners: Array<(event: MessageEvent) => void> = []
      addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
      postMessage(request: Record<string, unknown>) {
        let response: Record<string, unknown>
        if (request.type === 'configure') {
          response = { type: 'ready', requestId: request.requestId, semanticVersion: 'e2e', repository: settings.repository, relays: settings.relays, rebuilt: false }
        } else if (request.type === 'query') {
          const query = request.query as string
          const payload = query === 'task-workspace' ? qualifiedWorkspace : query === 'board' ? { columns: [], unconfigured: true } : []
          response = { type: 'query-result', requestId: request.requestId, query, payload, coverage: 'complete', evidence: qualifiedWorkspace.evidence }
        } else {
          response = { type: 'ready', requestId: request.requestId, semanticVersion: 'e2e', repository: settings.repository, relays: settings.relays, rebuilt: false }
        }
        queueMicrotask(() => this.listeners.forEach((listener) => listener({ data: response } as MessageEvent)))
      }
      terminate() {}
    }
    ;(window as unknown as { Worker: typeof Worker }).Worker = QualifiedWorker as unknown as typeof Worker

    class RelaySocket {
      static OPEN = 1
      readyState = 1
      private listeners = new Map<string, Array<(event: Event | MessageEvent) => void>>()
      constructor(_url: string) { queueMicrotask(() => this.emit('open', new Event('open'))) }
      addEventListener(type: string, listener: (event: Event | MessageEvent) => void) {
        this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener])
      }
      send(payload: string) {
        const message = JSON.parse(payload) as unknown[]
        if (message[0] === 'EVENT') {
          const event = message[1] as { id: string }
          this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', event.id, true, 'saved']) }))
        }
      }
      close() { this.emit('close', new CloseEvent('close')) }
      private emit(type: string, event: Event | MessageEvent) {
        for (const listener of this.listeners.get(type) ?? []) listener(event)
      }
    }
    ;(window as unknown as { WebSocket: typeof WebSocket }).WebSocket = RelaySocket as unknown as typeof WebSocket

    ;(window as unknown as { nostr: unknown }).nostr = {
      async getPublicKey() { return signerPubkey },
      async signEvent(event: Record<string, unknown>) {
        ;(window as unknown as { __signCount: number }).__signCount += 1
        return { ...event, pubkey: signerPubkey, id: 'd'.repeat(64), sig: 'e'.repeat(128) }
      },
      nip44: {
        async encrypt(_peer: string, plaintext: string) { return plaintext },
        async decrypt(_peer: string, ciphertext: string) { return ciphertext },
      },
    }
  }, {
    settings: { repository, relays: ['wss://relay.invalid'], coordinator: pubkey, signerMode: 'nip07', staleAfterSeconds: 300, theme: 'system', reducedMotion: false, nip46BunkerUrl: null },
    qualifiedWorkspace: workspace,
    signerPubkey: pubkey,
  })

  await page.goto('/settings/identity')
  await page.getByTestId('connect-nip07').click()
  await expect(page.getByTestId('disconnect-signer')).toBeVisible()
  await page.waitForFunction(async () => (await indexedDB.databases()).some(
    (database) => database.name === 'manifest-web' && database.version === 2,
  ))

  await page.evaluate(({ repo, source, base }) => new Promise<void>((resolve, reject) => {
    const request = indexedDB.open('manifest-web')
    request.onerror = () => reject(request.error)
    request.onsuccess = () => {
      const db = request.result
      const transaction = db.transaction('projection_tasks', 'readwrite')
      // `compatibilityRevision` is what `MutationService.baseRevision` reads.
      // Seeding only `sourceEventId` leaves the service with no base, and the
      // resolution is refused with "no observed checkpoint for this task"
      // before the signer is ever reached.
      transaction.objectStore('projection_tasks').put({ repository: repo, taskId: 'task-1', sourceEventId: source, compatibilityRevision: base })
      transaction.oncomplete = () => { db.close(); resolve() }
      transaction.onerror = () => reject(transaction.error)
    }
  }), { repo: repository, source: checkpoint, base: revision })

  await page.evaluate(() => { history.pushState(null, '', '/tasks/task-1'); dispatchEvent(new PopStateEvent('popstate')) })
  await expect(page.getByRole('heading', { name: 'Certified winner' })).toBeVisible()
  await page.getByRole('tab', { name: 'Conflicts' }).click()
  await page.getByRole('button', { name: 'Plan resolution' }).click()
  await page.getByRole('radio', { name: /loser:/ }).check()
  await page.getByRole('button', { name: 'Sign resolution' }).click()

  await expect.poll(() => page.evaluate(() => (window as unknown as { __signCount: number }).__signCount)).toBeGreaterThan(0)
  await expect(page.getByRole('heading', { name: 'Certified winner' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Retained loser' })).toHaveCount(0)
})
