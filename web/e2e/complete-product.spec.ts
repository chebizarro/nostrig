import { expect, test } from '@playwright/test'

const origin = 'http://127.0.0.1:4173'
const owner = 'a'.repeat(64)
const repository = `30617:${owner}:complete-product`
const evidence = { coverage: 'complete', reasons: [], relays: ['wss://relay.invalid'], relaysAnswering: ['wss://relay.invalid'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1 }

for (const signerMode of ['nip07', 'nip46'] as const) {
  test(`fresh relay-only product journey with ${signerMode}`, async ({ page, context }) => {
    const forbidden: string[] = []
    await context.route('**/*', async (route) => {
      const request = route.request(); const url = new URL(request.url())
      if (url.origin !== origin) { forbidden.push(request.url()); await route.abort('blockedbyclient'); return }
      await route.continue()
    })
    await page.addInitScript(({ repo, pubkey, qualified }) => {
      ;(window as any).__materialized = false; (window as any).__published = false; (window as any).__signCount = 0; (window as any).__evidence = qualified
      const task = { taskId: 'accepted-task', displayLabel: 'accepted-task', aliasStanding: 'canonical-id', certifiedAlias: null, otherAliases: [], title: 'Materialized signed change', status: 'open', statusCategory: 'unstarted', workflowStateId: null, assignee: null, cycleId: null, projectIds: [], updatedAt: 1, completeness: 'complete', completenessReason: 'complete', foldSource: 'history', conflictCount: 0, pendingOperationCount: 0 }
      class WorkerMock {
        listeners: Array<(event: MessageEvent) => void> = []
        addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
        postMessage(request: any) {
          let response: any
          if (request.type === 'configure') response = { type: 'ready', requestId: request.requestId, semanticVersion: 'e2e', repository: repo, relays: ['wss://relay.invalid'], rebuilt: false }
          else if (request.type === 'storage') response = { type: 'storage-result', requestId: request.requestId, action: request.action, diagnostics: { rawEvents: 1, coverage: 1, taskProjections: 1, entityProjections: 1, inbox: 0, queue: 0, databaseVersion: 2, projectionVersion: 2 }, exported: {} }
          else { const payload = request.query === 'tasks' ? ((window as any).__materialized ? [task] : []) : request.query === 'roadmap' ? { rows: [], rollups: [], unscheduled_task_ids: [], complete: true, incomplete_reasons: [] } : []; const currentEvidence = (window as any).__evidence; response = { type: 'query-result', requestId: request.requestId, query: request.query, payload, coverage: currentEvidence.coverage, evidence: currentEvidence } }
          queueMicrotask(() => this.listeners.forEach((listener) => listener({ data: response } as MessageEvent)))
        }
        terminate() {}
      }
      ;(window as any).Worker = WorkerMock
      const signer = { pubkey, async sign(event: any) { (window as any).__signCount += 1; (window as any).__published = true; return { ...event, pubkey, id: '1'.repeat(64), sig: '2'.repeat(128) } }, async nip44Encrypt(_peer: string, value: string) { return value }, async nip44Decrypt(_peer: string, value: string) { return value }, async close() {} }
      ;(window as any).nostr = { getPublicKey: async () => pubkey, signEvent: signer.sign, nip44: { encrypt: signer.nip44Encrypt, decrypt: signer.nip44Decrypt } }
      ;(window as any).nostrBunker = { connect: async () => signer }
      class SocketMock { static OPEN = 1; readyState = 1; listeners = new Map<string, Function[]>(); constructor() { queueMicrotask(() => this.emit('open', new Event('open'))) } addEventListener(type: string, listener: Function) { this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]) } send(raw: string) { const message = JSON.parse(raw); if (message[0] === 'EVENT') this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', message[1].id, true, 'saved']) })) } close() {} emit(type: string, event: Event) { for (const listener of this.listeners.get(type) ?? []) listener(event) } }
      ;(window as any).WebSocket = SocketMock
    }, { repo: repository, pubkey: owner, qualified: evidence })

    await page.goto('/settings/connection')
    await page.getByTestId('repository-input').fill(repository); await page.getByTestId('relays-input').fill('wss://relay.invalid'); await page.getByTestId('coordinator-input').fill(owner); await page.getByTestId('save-settings').click()
    await expect(page.getByTestId('repository-status')).toHaveText(repository)
    for (const path of ['/tasks','/board','/roadmap','/projects/demo','/cycles/demo','/dashboards','/inbox','/triage','/admin/hierarchy','/settings/evidence','/settings/storage','/settings/service-worker','/settings/queue','/outbox']) { await page.goto(path); await expect(page.locator('main')).toBeVisible() }

    await page.goto('/settings/identity')
    if (signerMode === 'nip07') await page.getByTestId('connect-nip07').click()
    else { await page.getByTestId('bunker-input').fill(`bunker://${owner}?relay=wss%3A%2F%2Frelay.invalid&secret=memory-only`); await page.getByTestId('connect-nip46').click() }
    await expect(page.getByTestId('signer-identity')).toBeVisible()
    await page.evaluate(() => { history.pushState(null, '', '/outbox'); dispatchEvent(new PopStateEvent('popstate')) })
    await expect(page.getByTestId('create-task-form')).toBeVisible()
    await page.getByTestId('create-task-id').fill('accepted-task'); await page.getByTestId('create-title').fill('Materialized signed change'); await page.getByTestId('create-task-form').getByRole('button').click()
    await expect.poll(() => page.evaluate(() => (window as any).__signCount)).toBeGreaterThan(0)
    await page.evaluate(() => { history.pushState(null, '', '/tasks'); dispatchEvent(new PopStateEvent('popstate')) })
    await expect(page.getByText('Materialized signed change')).toHaveCount(0)
    await page.evaluate((qualified) => { (window as any).__evidence = { ...qualified, coverage: 'bounded_incomplete', reasons: ['relay-disconnected'], relaysAnswering: [] } }, evidence)
    await page.evaluate(() => { history.pushState(null, '', '/outbox'); dispatchEvent(new PopStateEvent('popstate')) })
    await expect(page.getByTestId('create-task-form')).toBeVisible()
    await page.evaluate(() => { history.pushState(null, '', '/tasks'); dispatchEvent(new PopStateEvent('popstate')) })
    await expect(page.getByTestId('coverage')).toHaveAttribute('data-coverage', 'bounded_incomplete')
    await page.evaluate((qualified) => { (window as any).__evidence = qualified; (window as any).__materialized = true }, evidence)
    await page.evaluate(() => { history.pushState(null, '', '/outbox'); dispatchEvent(new PopStateEvent('popstate')) })
    await expect(page.getByTestId('create-task-form')).toBeVisible()
    await page.evaluate(() => { history.pushState(null, '', '/tasks'); dispatchEvent(new PopStateEvent('popstate')) })
    await expect(page.getByText('Materialized signed change')).toBeVisible()
    await expect(page.getByTestId('coverage')).toHaveAttribute('data-coverage', 'complete')
    expect(await page.evaluate(() => (window as any).__published)).toBe(true)
    expect(forbidden).toEqual([])
  })
}
