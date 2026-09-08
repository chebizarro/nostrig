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
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'team', displayName: 'Web', visibility: 'public', sourceEventId: eventId }], count: 1 },
  grants: { rows: [{ coordinate: 'grant-coordinate', team, principal: owner, grantId: 'e'.repeat(64), state: 'active', roles: ['admin'], repositoryScopes: [repository], methodScopes: [], expiresAt: null, policy, policyEventId: eventId, frontier: ['e'.repeat(64)], sourceEventId: eventId, appCoordinate: null }], count: 1 },
  workflows: { rows: [{ coordinate: 'workflow-coordinate', scope: team, repository, team, policy, policyEventId: eventId, sourceEventId: eventId, initialStateId: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted', disabled: false }], data: { schema: 'manifest.workflow-configuration.v1', repository, team, policy, policy_event_id: eventId, initial_state_id: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted' }], priorities: [0,1,2,3,4].map((value) => ({ value, name: `P${value}` })) } }], count: 1 },
  templates: { rows: [{ coordinate: 'template-coordinate', scope: repository, sourceEventId: eventId, template }], count: 1 },
  // The apps collection is part of the snapshot the Worker serves, and the
  // grants panel now reads it to say WHICH APP an installation installs. It was
  // absent here, which is how a fixture drifts from the shape it stands in for.
  apps: { rows: [], count: 0 },
  viewer: { level: 'owner', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true, grantId: null, policy, policyEventId: eventId, coordinator: owner, evidenceEventIds: [eventId], complete: true, reason: null },
  evidence,
}

for (const action of ['grant', 'revoke', 'workflow', 'template'] as const) {
test(`signs a typed ${action} action while retaining the observed snapshot until materialization`, async ({ page }) => {
  await page.addInitScript(({ settings, qualifiedSnapshot, signerPubkey, qualifiedEvidence }) => {
    localStorage.setItem('manifest.web.settings.v2', JSON.stringify(settings)); (window as any).__signCount = 0; (window as any).__relayReceived = []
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
    // --- the coordinator's half of the exchange ---------------------------
    //
    // `submitMutation` does not finish when a relay says OK. The OK means one
    // relay stored the envelope; the *outcome* is a second NIP-59 wrap the
    // coordinator sends back, correlated to this command, and the client waits
    // 30s for it. Until this fixture produced one, every admin test stopped at
    // the OK and the whole response leg -- correlation, unwrapping, the
    // acknowledged disposition -- was unexercised (nostrig-gay1).
    //
    // The response is built the way a coordinator builds it: a kind-25910 rumor
    // carrying a JSON-RPC result and naming the command in an `e` tag, sealed
    // into a kind-13 and wrapped in a kind-1059 addressed to the caller. The
    // NIP-44 layers are the identity functions the signer mock provides, so the
    // envelope's *structure* is real and only its cryptography is stubbed.
    const hex = (bytes: ArrayBuffer) => [...new Uint8Array(bytes)].map((byte) => byte.toString(16).padStart(2, '0')).join('')
    // The NIP-01 id preimage, escape set included. A rumor whose id does not
    // hash its own bytes is discarded by `unwrapGiftWrap`, so this has to agree
    // with the application's serializer rather than approximate it.
    const quote = (value: string) => {
      let out = '"'
      for (const char of value) {
        out += char === '"' ? '\\"' : char === '\\' ? '\\\\' : char === '\n' ? '\\n' : char === '\r' ? '\\r' : char === '\t' ? '\\t' : char
      }
      return `${out}"`
    }
    const eventId = async (event: any) => hex(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(
      `[0,"${event.pubkey}",${event.created_at},${event.kind},[${event.tags.map((tag: string[]) => `[${tag.map(quote).join(',')}]`).join(',')}],${quote(event.content)}]`,
    )))
    // The command's correlation id and rumor id are inside a wrap encrypted to
    // the coordinator under an ephemeral key, so the fixture cannot read them
    // off the wire -- exactly as a real relay cannot. It reads them from the
    // client's own signed queue entry instead, matched on the wrap id the relay
    // was just handed, which correlates the answer to this command and no other.
    const queuedCommand = (wrapEventId: string) => new Promise<any>((resolve, reject) => {
      const request = indexedDB.open('manifest-web')
      request.onerror = () => reject(request.error)
      request.onsuccess = () => {
        const db = request.result
        const rows = db.transaction('mutation_queue', 'readonly').objectStore('mutation_queue').getAll()
        rows.onerror = () => { db.close(); reject(rows.error) }
        rows.onsuccess = () => { db.close(); resolve(rows.result.find((entry: any) => entry.wrapEventId === wrapEventId) ?? null) }
      }
    })
    const responseWrap = async (caller: string, coordinator: string, tags: string[][], body: unknown) => {
      const rumor: any = { kind: 25910, pubkey: coordinator, created_at: Math.floor(Date.now() / 1000), tags, content: JSON.stringify(body) }
      // No `sig` field: a rumor is unsigned by construction and one carrying a
      // signature is refused, so this must be omitted rather than zeroed.
      const sealed = { ...rumor, id: await eventId(rumor) }
      const seal = { kind: 13, id: 'c'.repeat(64), pubkey: coordinator, created_at: rumor.created_at, tags: [], content: JSON.stringify(sealed), sig: '3'.repeat(128) }
      const wrap: any = { kind: 1059, pubkey: 'b'.repeat(64), created_at: rumor.created_at, tags: [['p', caller]], content: JSON.stringify(seal) }
      return { ...wrap, id: await eventId(wrap), sig: '4'.repeat(128) }
    }

    class SocketMock {
      static OPEN = 1; readyState = 1; listeners = new Map<string, Array<(event: any) => void>>()
      // The response waiter's own subscription, told apart from every other
      // stream by the ephemeral wrap kind that only it asks for.
      responseSubscriptions: string[] = []
      constructor() { queueMicrotask(() => this.emit('open', new Event('open'))) }
      addEventListener(type: string, listener: (event: any) => void) { this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]) }
      send(raw: string) {
        const message = JSON.parse(raw)
        if (message[0] === 'REQ') {
          if (message.slice(2).some((filter: any) => Array.isArray(filter?.kinds) && filter.kinds.includes(21059))) {
            this.responseSubscriptions.push(message[1])
          }
          return
        }
        if (message[0] !== 'EVENT') return
        ;(window as any).__relayReceived.push(message[1])
        // Answered on a LATER TURN, never inside `send`. `RelayPublisher.publish`
        // calls `pool.publishToAll` -- which reaches this method synchronously --
        // and only then registers the waiter for the event id. A socket that
        // replied inside `send` would answer before anyone was listening, the OK
        // would be dropped on the floor, and every publish here would sit out its
        // full 5s timeout and report an ambiguous outcome. The publish path would
        // then be untested while the tests still passed.
        queueMicrotask(() => this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', message[1].id, true, 'saved']) })))
        // The coordinator's answer is PREPARED here and delivered only when the
        // test asks for it. Sending it as soon as the OK went out would make the
        // `published` phase a sub-millisecond flicker that no assertion could
        // reliably observe, and the test would be racing the fixture rather than
        // proving the two legs are distinct.
        ;(window as any).__coordinatorAnswer = (async () => {
          const entry = await queuedCommand(message[1].id)
          if (entry === null) throw new Error('the fixture found no queued command for the published wrap')
          const wraps = [
            // A wrap addressed to this caller that answers somebody else's
            // command. It carries an ERROR, so a client that accepted any
            // arriving wrap would report a refusal here and this test would say
            // so -- which is what makes the correlation check load-bearing
            // rather than incidentally satisfied.
            await responseWrap(entry.signerPubkey, entry.recipient, [['p', entry.signerPubkey], ['e', 'f'.repeat(64)]], {
              jsonrpc: '2.0', id: '1', error: { code: 403, message: 'refused: a command this caller never sent' },
            }),
            await responseWrap(entry.signerPubkey, entry.recipient, [['p', entry.signerPubkey], ['e', entry.requestEventId]], {
              jsonrpc: '2.0', id: entry.correlationId, result: { accepted: true, request_event_id: entry.requestEventId },
            }),
          ]
          return () => {
            for (const subscription of this.responseSubscriptions) {
              for (const wrap of wraps) {
                this.emit('message', new MessageEvent('message', { data: JSON.stringify(['EVENT', subscription, wrap]) }))
              }
            }
          }
        })()
      }
      close() {}
      emit(type: string, event: any) { for (const listener of this.listeners.get(type) ?? []) listener(event) }
    }
    ;(window as any).WebSocket = SocketMock
    ;(window as any).__deliverCoordinatorResponse = async () => {
      const answer = (window as any).__coordinatorAnswer
      if (answer === undefined) throw new Error('no command was published for the coordinator to answer')
      ;(await answer)()
    }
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

  // The signed event actually reached the relay, asserted on what the fake
  // relay RECEIVED rather than on what the screen says. Signing and publishing
  // are separate steps and only the first is proven by `__signCount`, so
  // without this the publish path could be entirely broken and every assertion
  // below would still pass.
  await expect.poll(() => page.evaluate(() => (window as any).__relayReceived.length)).toBe(1)
  const [published] = await page.evaluate(() => (window as any).__relayReceived)
  // A NIP-59 gift wrap addressed to the coordinator, under an ephemeral key --
  // not the inner signed event, whose id the signer mock fixes at '1'*64. The
  // wrapper is what the relay is asked to store, so it is what is asserted.
  expect(published.kind).toBe(1059)
  expect(published.id).toMatch(/^[0-9a-f]{64}$/)
  expect(published.sig).toMatch(/^[0-9a-f]{128}$/)
  expect(published.pubkey).not.toBe(owner)
  expect(published.tags).toContainEqual(['p', owner])

  // ...and the relay's OK was HEARD. This receipt flips to `published` the
  // moment `publish` resolves, so it is the observable that separates "the OK
  // arrived" from "the OK was dropped and the timeout expired".
  //
  // The 2s budget is the regression guard and is deliberately BELOW the
  // publisher's 5s OK timeout: if the fixture ever answers inside `send` again,
  // the OK is dropped, `publish` resolves only when that timeout expires, and
  // this assertion fails instead of passing five seconds late.
  await expect(page.getByTestId('pending-intent')).toHaveAttribute('data-phase', 'published', { timeout: 2_000 })

  // A stored OK is not an outcome, and the client must not present it as one.
  // The relay has accepted the envelope and the coordinator has said nothing,
  // so there is no disposition to report yet. If this ever becomes non-empty
  // the client is inventing an outcome from a delivery receipt.
  await expect(page.getByTestId('mutation-outcome')).toHaveCount(0)

  // Now the coordinator answers: two wraps, one for somebody else's command
  // carrying a refusal and one correlated to this one carrying a result. Only
  // the second may be acted on.
  await page.evaluate(() => (window as any).__deliverCoordinatorResponse())

  // The budget is the regression guard and is far BELOW `submitMutation`'s 30s
  // wait: if the response is ever dropped -- an uncorrelated match, a wrap the
  // subscription never asked for, an unwrap that fails silently -- the client
  // sits out that whole timeout and reports an ambiguous outcome. Failing here
  // in five seconds says so; a 30s budget would let the same regression pass
  // twenty-nine seconds late.
  await expect(page.getByTestId('mutation-outcome')).toHaveText(
    /^The coordinator acknowledged this command\./, { timeout: 5_000 },
  )
  await expect(page.getByTestId('pending-intent')).toHaveAttribute('data-phase', 'acknowledged', { timeout: 5_000 })

  if (action === 'grant') await expect(page.getByText(/visible grants/)).toBeVisible()
  if (action === 'revoke') await expect(page.getByText('active', { exact: true })).toBeVisible()
  if (action === 'workflow') await expect(page.getByText('Open', { exact: true })).toBeVisible()
  if (action === 'template') await expect(page.getByText('Observed template', { exact: true })).toBeVisible()
})
}
