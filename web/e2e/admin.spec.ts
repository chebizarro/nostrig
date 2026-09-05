import { expect, test } from '@playwright/test'

const owner = 'a'.repeat(64), eventId = 'd'.repeat(64)
const repository = `30617:${owner}:admin-e2e`
const policy = `30910:${owner}:policy:${encodeURIComponent(repository)}:current`
const organization = `30910:${owner}:org:${encodeURIComponent(repository)}:org`
const team = `30910:${owner}:team:${encodeURIComponent(organization)}:team`
const evidence = { coverage: 'complete', reasons: [], relays: ['wss://relay.invalid'], relaysAnswering: ['wss://relay.invalid'], filterDigests: ['f'.repeat(64)], lastSuccessAt: 1, highWaterCreatedAt: 1 }
const template = { schema: 'manifest.template.v1', repository, template_id: 'bug', variant: 'issue', policy, policy_event_id: eventId, name: 'Observed template', issue: { title_pattern: 'Bug' } }
const snapshot = {
  generationId: eventId, repository,
  organizations: { rows: [{ coordinate: organization, id: 'org', displayName: 'Engineering', visibility: 'private', sourceEventId: eventId }], count: 1 },
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'team', displayName: 'Web', visibility: 'private', sourceEventId: eventId }], count: 1 },
  grants: { rows: [{ coordinate: 'grant-coordinate', team, principal: owner, grantId: 'e'.repeat(64), state: 'active', roles: ['admin'], repositoryScopes: [repository], methodScopes: [], expiresAt: null, policy, policyEventId: eventId, frontier: ['e'.repeat(64)], sourceEventId: eventId }], count: 1 },
  workflows: { rows: [{ coordinate: 'workflow-coordinate', scope: team, repository, team, policy, policyEventId: eventId, sourceEventId: eventId, initialStateId: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted', disabled: false }], data: { schema: 'manifest.workflow-configuration.v1', repository, team, policy, policy_event_id: eventId, initial_state_id: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted' }], priorities: [0,1,2,3,4].map((value) => ({ value, name: `P${value}` })) } }], count: 1 },
  templates: { rows: [{ coordinate: 'template-coordinate', scope: repository, sourceEventId: eventId, template }], count: 1 },
  viewer: { level: 'owner', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true, grantId: null, policy, policyEventId: eventId, coordinator: owner, evidenceEventIds: [eventId], complete: true, reason: null },
  evidence,
}

for (const action of ['grant', 'revoke', 'workflow', 'template'] as const) {
test(`signs a typed ${action} action while retaining the observed snapshot until materialization`, async ({ page }) => {
  await page.addInitScript(({ settings, qualifiedSnapshot, signerPubkey, qualifiedEvidence }) => {
    localStorage.setItem('manifest.web.settings.v2', JSON.stringify(settings)); (window as any).__signCount = 0
    class WorkerMock {
      listeners: Array<(event: MessageEvent) => void> = []
      addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
      postMessage(request: any) {
        const payload = request.query === 'admin-snapshot' ? qualifiedSnapshot : request.query === 'roadmap' ? { rows: [], rollups: [], unscheduled_task_ids: [], complete: true } : []
        const response = request.type === 'query' ? { type: 'query-result', requestId: request.requestId, query: request.query, payload, coverage: 'complete', evidence: qualifiedEvidence } : { type: 'ready', requestId: request.requestId, semanticVersion: 'e2e', repository: settings.repository, relays: settings.relays, rebuilt: false }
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
    ;(window as any).nostr = { async getPublicKey() { return signerPubkey }, async signEvent(event: any) { (window as any).__signCount += 1; return { ...event, pubkey: signerPubkey, id: '1'.repeat(64), sig: '2'.repeat(128) } }, nip44: { async encrypt(_: string, value: string) { return value }, async decrypt(_: string, value: string) { return value } } }
  }, { settings: { repository, relays: ['wss://relay.invalid'], coordinator: owner, signerMode: 'nip07', staleAfterSeconds: 300, theme: 'system', reducedMotion: false, nip46BunkerUrl: null }, qualifiedSnapshot: snapshot, signerPubkey: owner, qualifiedEvidence: evidence })

  await page.goto('/settings/identity'); await page.getByTestId('connect-nip07').click()
  const section = action === 'workflow' ? 'workflows' : action === 'template' ? 'templates' : 'grants'
  await page.evaluate((target) => { history.pushState(null, '', `/admin/${target}`); dispatchEvent(new PopStateEvent('popstate')) }, section)
  if (action === 'grant') {
    await page.getByLabel('Principal public key').fill('c'.repeat(64)); await page.getByRole('button', { name: 'Review grant' }).click()
  } else if (action === 'revoke') {
    await page.getByRole('button', { name: 'Review revocation' }).click()
  } else if (action === 'workflow') {
    await page.getByLabel('Name for open').fill('Pending open'); await page.getByRole('button', { name: 'Review workflow update' }).click()
  } else {
    await expect(page.getByLabel('Name')).toHaveValue('Observed template'); await page.getByLabel('Name').fill('Pending template'); await page.getByRole('button', { name: 'Review template update' }).click()
  }
  await page.getByRole('button', { name: 'Sign and publish' }).click()
  await expect.poll(() => page.evaluate(() => (window as any).__signCount)).toBeGreaterThan(0)
  if (action === 'grant') await expect(page.getByText(/visible grants/)).toBeVisible()
  if (action === 'revoke') await expect(page.getByText('active', { exact: true })).toBeVisible()
  if (action === 'workflow') await expect(page.getByText('Open', { exact: true })).toBeVisible()
  if (action === 'template') await expect(page.getByText('Observed template', { exact: true })).toBeVisible()
})
}
