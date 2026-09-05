import { expect, test } from '@playwright/test'

const owner = 'a'.repeat(64), submitter = 'b'.repeat(64)
const repository = `30617:${owner}:manifest`
const coordinate = `30910:${submitter}:intake:${encodeURIComponent(repository)}:${'1'.repeat(64)}`
const evidence = { coverage: 'complete', reasons: [], relays: ['wss://relay.invalid'], relaysAnswering: ['wss://relay.invalid'], filterDigests: ['f'.repeat(64)], lastSuccessAt: 1, highWaterCreatedAt: 1 }

test('direct withdrawal remains old until the signed operation is observed and folded', async ({ page }) => {
  await page.addInitScript(({ settings, repo, intake, signerPubkey, qualifiedEvidence }) => {
    localStorage.setItem('manifest.web.settings.v2', JSON.stringify(settings))
    Object.assign(window, { __observed: false, __signCount: 0 })
    const row = () => ({ coordinate: intake, title: 'Outside report', submitter: signerPubkey, currentRevision: '1'.repeat(64), canWithdraw: true, fold: { dispositions: {}, reasons: {}, fold: { coordinate: intake, has_request: true, baseline: { disposition: 'admitted', mode: 'anyone', policy_event_id: '2'.repeat(64), submitter_is_writer: false }, baseline_resolved: true, state: (window as any).__observed ? 'withdrawn' : 'new', disposition: 'admitted', observed_frontier: [], history: [], sla: { applies: false, settled: true }, completeness: { request_observed: true, admission_resolved: true, configuration_resolved: true, decisions_settled: true, template_deferred: false } } } })
    class WorkerMock {
      listeners: Array<(event: MessageEvent) => void> = []
      addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
      postMessage(request: any) {
        const payload = request.query === 'triage' ? { rows: [row()], count: 1, complete: true, incompleteReasons: [], canTriage: false } : request.query === 'intake-detail' ? row() : request.query === 'roadmap' ? { rows: [], rollups: [], unscheduled_task_ids: [], complete: true } : []
        const response = request.type === 'query' ? { type: 'query-result', requestId: request.requestId, query: request.query, payload, coverage: 'complete', evidence: qualifiedEvidence } : { type: 'ready', requestId: request.requestId, semanticVersion: 'e2e', repository: repo, relays: settings.relays, rebuilt: false }
        queueMicrotask(() => this.listeners.forEach((listener) => listener({ data: response } as MessageEvent)))
      }
      terminate() {}
    }
    ;(window as any).Worker = WorkerMock
    class SocketMock {
      static OPEN = 1; readyState = 1; listeners = new Map<string, Array<(event: any) => void>>()
      constructor() { queueMicrotask(() => this.emit('open', new Event('open'))) }
      addEventListener(type: string, listener: (event: any) => void) { this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]) }
      send(raw: string) { const message = JSON.parse(raw); if (message[0] === 'EVENT') this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', message[1].id, true, 'saved']) })) }
      close() {}
      emit(type: string, event: any) { for (const listener of this.listeners.get(type) ?? []) listener(event) }
    }
    ;(window as any).WebSocket = SocketMock
    ;(window as any).nostr = { async getPublicKey() { return signerPubkey }, async signEvent(event: any) { (window as any).__signCount += 1; return { ...event, pubkey: signerPubkey, id: 'd'.repeat(64), sig: 'e'.repeat(128) } }, nip44: { async encrypt(_: string, value: string) { return value }, async decrypt(_: string, value: string) { return value } } }
  }, { settings: { repository, relays: ['wss://relay.invalid'], coordinator: owner, signerMode: 'nip07', staleAfterSeconds: 300, theme: 'system', reducedMotion: false, nip46BunkerUrl: null }, repo: repository, intake: coordinate, signerPubkey: submitter, qualifiedEvidence: evidence })

  await page.goto('/settings/identity'); await page.getByTestId('connect-nip07').click()
  await page.getByRole('link', { name: 'Triage' }).click(); await page.getByRole('button', { name: /Outside report/ }).click()
  await expect(page.getByText('new', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'withdraw' }).click(); await page.getByRole('button', { name: 'Sign withdraw' }).click()
  await expect.poll(() => page.evaluate(() => (window as any).__signCount)).toBe(1)
  await expect(page.getByText('new', { exact: true })).toBeVisible()
  await page.evaluate(() => { (window as any).__observed = true })
  await page.getByTestId('sync').click()
  await expect(page.getByText('withdrawn', { exact: true })).toBeVisible()
})
