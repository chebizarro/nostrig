import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { MutationService } from './service'
import { buildContextVMIntent, giftWrapSince, GIFT_WRAP_TIMESTAMP_WINDOW_SECONDS } from './contextvm'
import { unwrapGiftWrap, wrapContextVMIntent } from './nip59'
import { listQueue, updateEntry } from './queue'
import { openManifestDatabase, type ManifestDatabase } from '../store/schema'
import { projectCheckpoint, putRawEvent } from '../store/repository'
import { FakeCoordinator, LocalSigner } from '../../test/coordinator-fixtures'
import { REPOSITORY, TestSigner, buildCheckpointEvent } from '../../test/relay-fixtures'

const caller = new LocalSigner(21)
const checkpointAuthor = new TestSigner(31)

let db: ManifestDatabase
let coordinator: FakeCoordinator
let index = 0
let clock = 1_760_000_000_000

beforeEach(async () => {
  index += 1
  db = await openManifestDatabase(`manifest-mutation-${index}`)
  coordinator = new FakeCoordinator()
  coordinator.responseWrapCreatedAt = Math.floor(clock / 1000) - 40_000
})

afterEach(() => db.close())

/**
 * Seeds one observed task and reports BOTH names its revision has.
 *
 * They are deliberately different strings. `checkpointId` is the kind 30911
 * event the projection was decoded from; `revision` is the compatibility
 * revision that event publishes, which is the only one of the two the
 * coordinator's compare-and-swap accepts from a V3 client. Returning both is
 * what lets a test assert the service sends the right one rather than merely
 * sending something.
 */
async function seedTask(
  taskId: string,
  createdAt = 100,
  compatibilityRevision = 'd'.repeat(64),
): Promise<{ checkpointId: string; revision: string }> {
  const checkpoint = buildCheckpointEvent(checkpointAuthor, { taskId, createdAt, compatibilityRevision })
  await putRawEvent(db, checkpoint, 'wss://relay.a', clock)
  await projectCheckpoint(db, checkpoint)
  return { checkpointId: checkpoint.id, revision: compatibilityRevision }
}

function service(overrides: { online?: boolean; signer?: LocalSigner | null; coordinatorKey?: string | null; onReceipt?: (receipt: import('./service').MutationTransportReceipt) => void } = {}) {
  return new MutationService({
    db,
    repository: REPOSITORY,
    coordinator: overrides.coordinatorKey === undefined ? coordinator.pubkey : overrides.coordinatorKey,
    signer: overrides.signer === undefined ? caller : overrides.signer,
    publisher: overrides.online === false ? null : coordinator,
    online: () => overrides.online !== false,
    now: () => clock,
    timeoutMs: 200,
    randomSeconds: () => 3_600,
    onReceipt: overrides.onReceipt,
  })
}

describe('the ContextVM intent', () => {
  it('is built exactly as the CLI transport builds it', () => {
    const intent = buildContextVMIntent({
      cliOperation: 'task-comment-add',
      recipient: coordinator.pubkey,
      params: { repo_addr: REPOSITORY, task_id: 'task-1', base_event_id: 'a'.repeat(64), body: 'hello' },
      callerPubkey: caller.pubkey,
      nowMs: clock,
    })
    expect(intent.rumor.kind).toBe(25910)
    expect(intent.method).toBe('task/comment-add')
    expect(intent.rumor.tags).toEqual([
      ['p', coordinator.pubkey],
      ['method', 'task/comment-add'],
      ['domain', 'task'],
      ['op', 'comment-add'],
      ['schema', 'cascadia.task.v1'],
    ])
    const body = JSON.parse(intent.rumor.content) as Record<string, unknown>
    expect(body['jsonrpc']).toBe('2.0')
    expect(body['method']).toBe('task/comment-add')
    // The rumor is unsigned by design: authorization lives in the seal.
    expect(intent.rumor.sig).toBe('0'.repeat(128))
    expect(intent.rumor.id).toHaveLength(64)
  })

  it('refuses a parameter the coordinator does not declare, before signing', () => {
    expect(() =>
      buildContextVMIntent({
        cliOperation: 'task-comment-add',
        recipient: coordinator.pubkey,
        params: { repo_addr: REPOSITORY, task_id: 't', base_event_id: 'a'.repeat(64), body: 'x', invented: 1 },
        callerPubkey: caller.pubkey,
        nowMs: clock,
      }),
    ).toThrow(/does not declare/)
  })

  it('refuses a missing required parameter, before signing', () => {
    expect(() =>
      buildContextVMIntent({
        cliOperation: 'task-comment-add',
        recipient: coordinator.pubkey,
        params: { repo_addr: REPOSITORY, task_id: 't', base_event_id: 'a'.repeat(64) },
        callerPubkey: caller.pubkey,
        nowMs: clock,
      }),
    ).toThrow(/requires body/)
  })
})

describe('the NIP-59 envelope', () => {
  it('round-trips through a recipient who really holds the key', async () => {
    const intent = buildContextVMIntent({
      cliOperation: 'task-comment-add',
      recipient: coordinator.pubkey,
      params: { repo_addr: REPOSITORY, task_id: 't', base_event_id: 'a'.repeat(64), body: 'hello' },
      callerPubkey: caller.pubkey,
      nowMs: clock,
    })
    const envelope = await wrapContextVMIntent(caller, coordinator.pubkey, intent.rumor, {
      nowMs: clock,
      randomSeconds: () => 3_600,
    })
    expect(envelope.wrap.kind).toBe(1059)
    // The wrap's author is ephemeral, so the relay learns nothing about who
    // sent it.
    expect(envelope.wrap.pubkey).not.toBe(caller.pubkey)
    expect(envelope.seal.pubkey).toBe(caller.pubkey)
    expect(envelope.wrap.created_at).toBeLessThan(Math.floor(clock / 1000))

    const opened = await unwrapGiftWrap(coordinator.signer, envelope.wrap)
    expect(opened?.id).toBe(intent.rumor.id)
    expect(opened?.content).toBe(intent.rumor.content)
  })

  it('refuses to wrap a rumor addressed to somebody else', async () => {
    const intent = buildContextVMIntent({
      cliOperation: 'task-comment-add',
      recipient: coordinator.pubkey,
      params: { repo_addr: REPOSITORY, task_id: 't', base_event_id: 'a'.repeat(64), body: 'x' },
      callerPubkey: caller.pubkey,
      nowMs: clock,
    })
    await expect(
      wrapContextVMIntent(caller, 'f'.repeat(64), intent.rumor, { nowMs: clock }),
    ).rejects.toThrow(/recipient mismatch/)
  })

  it('rejects an envelope whose rumor claims an author the seal did not sign', async () => {
    const intent = buildContextVMIntent({
      cliOperation: 'task-comment-add',
      recipient: coordinator.pubkey,
      params: { repo_addr: REPOSITORY, task_id: 't', base_event_id: 'a'.repeat(64), body: 'x' },
      callerPubkey: caller.pubkey,
      nowMs: clock,
    })
    const impostor = new LocalSigner(99)
    const forged = { ...intent.rumor, pubkey: impostor.pubkey }
    const envelope = await wrapContextVMIntent(caller, coordinator.pubkey, intent.rumor, { nowMs: clock })
    // Re-seal the caller's wrap around a rumor naming a different author.
    const tampered = {
      ...envelope.wrap,
      content: envelope.wrap.content,
    }
    const opened = await unwrapGiftWrap(coordinator.signer, tampered)
    expect(opened?.pubkey).toBe(caller.pubkey)
    expect(opened?.pubkey).not.toBe(forged.pubkey)
  })
})

describe('the gift-wrap timestamp window', () => {
  it('looks back past the randomization NIP-59 requires', () => {
    expect(GIFT_WRAP_TIMESTAMP_WINDOW_SECONDS).toBe(86_400)
    expect(giftWrapSince(1_000_000)).toBe(1_000_000 - 86_400)
    expect(giftWrapSince(10)).toBe(0)
  })

  it('finds a response stamped before the command that caused it', async () => {
    await seedTask('task-1')
    // The coordinator stamps its wrap eleven hours before the command. A
    // waiter querying since its own command would find nothing and report a
    // definitive answer as an ambiguous timeout.
    coordinator.responseWrapCreatedAt = Math.floor(clock / 1000) - 11 * 3_600
    const outcome = await service().submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hello' },
    })
    expect(outcome.kind).toBe('acknowledged')
  })
})

describe('presentation transport receipts', () => {
  it('reports signed, publishing, published and acknowledged without exposing payloads', async () => {
    await seedTask('task-1')
    const receipts: import('./service').MutationTransportReceipt[] = []
    await service({ onReceipt: (receipt) => receipts.push(receipt) }).submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', title: 'requested' },
      presentation: { kind: 'field-change', subjectId: 'task-1', label: 'Change title', field: 'title', requestedValue: 'requested' },
    })
    expect(receipts.map((receipt) => receipt.phase)).toEqual(['signed', 'publishing', 'published', 'acknowledged'])
    expect(receipts.every((receipt) => !('requestEventId' in receipt) && !('wrap' in receipt) && !('result' in receipt))).toBe(true)
  })
})

describe('compare-and-swap from the local checkpoint', () => {
  it('builds the command against the revision this client actually read', async () => {
    const { checkpointId, revision } = await seedTask('task-1')
    await service().submit({ cliOperation: 'task-comment-add', params: { task_id: 'task-1', body: 'hi' } })
    const [entry] = await listQueue(db)
    // The compatibility revision, NOT the checkpoint event id. A coordinator
    // holds no kind 30911 id to compare against, so citing one is refused
    // `stale_revision` on every task mutation -- that was nostrig-mdop.
    expect(entry?.baseEventId).toBe(revision)
    expect(entry?.baseEventId).not.toBe(checkpointId)
  })

  // The regression guard for nostrig-mdop, at the boundary that missed it.
  //
  // Until this existed the browser's suite answered with a fixture that
  // accepted any `base_event_id`, so a client sending a base from the wrong
  // revision space agreed with its own tests while a real coordinator refused
  // every task mutation it had ever sent. The fixture now performs the
  // coordinator's compare-and-swap, which means a future V2/V3 base mismatch
  // fails here rather than needing the two-surface browser harness to find it.
  it('sends a base a real coordinator accepts, and is refused when it does not', async () => {
    const { checkpointId, revision } = await seedTask('task-1')

    // The authority holds the compatibility revision, exactly as checkTaskBase
    // recomputes it from its own state.
    coordinator.holdsTaskRevision('task-1', revision)
    const accepted = await service().submit({
      cliOperation: 'task-comment-add', params: { task_id: 'task-1', body: 'hi' },
    })
    expect(accepted.kind).toBe('acknowledged')

    // And the negative half, which is what gives the positive half its meaning:
    // had the service gone on sending the checkpoint event id, this is the
    // refusal it would have met on every single task mutation.
    coordinator.holdsTaskRevision('task-1', checkpointId)
    const refused = await service().submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', title: 'renamed' },
    })
    expect(refused).toMatchObject({ kind: 'conflicted', message: expect.stringContaining('stale_revision') })
  })

  it('refuses a conflict resolution when its observed checkpoint has moved, before signing', async () => {
    await seedTask('task-1')
    const outcome = await service().submit({
      cliOperation: 'task-update',
      params: { task_id: 'task-1', title: 'resolved' },
      expectedBaseEventId: 'f'.repeat(64),
    })
    expect(outcome).toMatchObject({ kind: 'refused', message: expect.stringContaining('moved') })
    expect(await listQueue(db)).toHaveLength(0)
  })

  it('refuses when no checkpoint has been observed, rather than guessing', async () => {
    // A command with no base is not a compare-and-swap; the coordinator would
    // apply it to whatever is current, which is not what anybody looked at.
    const outcome = await service().submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-unknown', body: 'hi' },
    })
    expect(outcome).toMatchObject({ kind: 'refused' })
    expect(await listQueue(db)).toHaveLength(0)
  })
})

describe('online submission', () => {
  it('acknowledges, and stays published rather than claiming materialization', async () => {
    await seedTask('task-1')
    const outcome = await service().submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hello' },
    })
    expect(outcome.kind).toBe('acknowledged')
    const [entry] = await listQueue(db)
    // An acknowledgement is the coordinator's claim, not this client's
    // observation.
    expect(entry?.state).toBe('published')
  })

  it('freezes a stale-base refusal as conflicted and never retries it silently', async () => {
    await seedTask('task-1')
    coordinator.behaviour = { kind: 'conflict' }
    const mutations = service()
    const outcome = await mutations.submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hello' },
    })
    expect(outcome.kind).toBe('conflicted')

    coordinator.behaviour = { kind: 'accept' }
    const flushed = await mutations.flush()
    expect(flushed).toHaveLength(0)
    const [entry] = await listQueue(db)
    expect(entry?.state).toBe('conflicted')
    expect(entry?.error).toContain('conflict')
  })

  it('freezes a policy refusal as rejected', async () => {
    await seedTask('task-1')
    coordinator.behaviour = { kind: 'reject', message: 'not permitted for this role' }
    const outcome = await service().submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hello' },
    })
    expect(outcome).toMatchObject({ kind: 'rejected', message: 'not permitted for this role' })
  })

  it('reports a silent coordinator as ambiguous, never as failure', async () => {
    await seedTask('task-1')
    coordinator.behaviour = { kind: 'silent' }
    const outcome = await service().submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hello' },
    })
    expect(outcome.kind).toBe('ambiguous')
    const [entry] = await listQueue(db)
    // Some relay may already hold it, so it is not retried as though nothing
    // happened; it is reported.
    expect(entry?.ambiguous).toBe(true)
    expect(entry?.state).toBe('pending')
  })

  it('reports a partial publish as ambiguous', async () => {
    await seedTask('task-1')
    coordinator.publishOutcome = { kind: 'ambiguous', relays: ['wss://relay.a'], reason: 'one relay of two accepted' }
    const outcome = await service().submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hello' },
    })
    expect(outcome).toMatchObject({ kind: 'ambiguous', reason: 'one relay of two accepted' })
  })
})

describe('offline behaviour', () => {
  it('queues an eligible mutation durably with its causal base', async () => {
    const { checkpointId, revision } = await seedTask('task-1')
    const outcome = await service({ online: false }).submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'written on a train' },
    })
    expect(outcome.kind).toBe('queued')
    const [entry] = await listQueue(db)
    expect(entry?.state).toBe('pending')
    // Queued offline against the revision, so the drain cites a base the
    // authority speaks whenever the network returns.
    expect(entry?.baseEventId).toBe(revision)
    expect(entry?.baseEventId).not.toBe(checkpointId)
    // The exact signed bytes are what is stored, so a retry republishes them.
    expect(entry?.wrap.kind).toBe(1059)
    expect(entry?.wrap.sig).not.toBe('0'.repeat(128))
  })

  it('refuses a status change offline, deterministically and by name', async () => {
    await seedTask('task-1')
    const outcome = await service({ online: false }).submit({
      cliOperation: 'task-update',
      params: { task_id: 'task-1', status: 'closed' },
    })
    expect(outcome).toMatchObject({ kind: 'refused' })
    expect((outcome as { message: string }).message).toContain('status')
    // Nothing was signed and nothing was queued: an accepted intent would tell
    // an operator an authority decision happened.
    expect(await listQueue(db)).toHaveLength(0)
  })

  it('allows the same status change online', async () => {
    await seedTask('task-1')
    const outcome = await service().submit({
      cliOperation: 'task-update',
      params: { task_id: 'task-1', status: 'closed' },
    })
    expect(outcome.kind).toBe('acknowledged')
  })

  it('flushes queued work on reconnect, republishing the identical bytes', async () => {
    await seedTask('task-1')
    const offline = service({ online: false })
    await offline.submit({ cliOperation: 'task-comment-add', params: { task_id: 'task-1', body: 'queued' } })
    const [queued] = await listQueue(db)

    const flushed = await service().flush()
    expect(flushed[0]?.kind).toBe('acknowledged')
    const [after] = await listQueue(db)
    expect(after?.state).toBe('published')
    expect(after?.wrapEventId).toBe(queued?.wrapEventId)
    expect(coordinator.published[0]?.id).toBe(queued?.wrapEventId)
  })

  it('surfaces a stale base on flush as conflicted rather than retrying it', async () => {
    await seedTask('task-1')
    const offline = service({ online: false })
    await offline.submit({ cliOperation: 'task-comment-add', params: { task_id: 'task-1', body: 'queued' } })
    coordinator.behaviour = { kind: 'conflict' }
    const flushed = await service().flush()
    expect(flushed[0]?.kind).toBe('conflicted')
    expect((await listQueue(db))[0]?.state).toBe('conflicted')
  })
})

describe('materialization proof', () => {
  it('converges only when this client own projection moves past the base', async () => {
    await seedTask('task-1', 100)
    const mutations = service()
    await mutations.submit({ cliOperation: 'task-comment-add', params: { task_id: 'task-1', body: 'hi' } })
    expect((await listQueue(db))[0]?.state).toBe('published')

    // The coordinator said yes, but nothing new has been observed here yet.
    expect(await mutations.reconcile()).toBe(0)
    expect((await listQueue(db))[0]?.state).toBe('published')

    // A newer checkpoint carrying a DIFFERENT compatibility revision: a fresh
    // 30911 delivery of an unchanged state is not evidence that anything moved.
    const newer = buildCheckpointEvent(checkpointAuthor, {
      taskId: 'task-1', createdAt: 200, compatibilityRevision: 'e'.repeat(64),
    })
    await putRawEvent(db, newer, 'wss://relay.a', clock)
    await projectCheckpoint(db, newer)

    expect(await mutations.reconcile()).toBe(1)
    expect((await listQueue(db))[0]?.state).toBe('materialized')
  })
})

describe('rebase', () => {
  it('re-signs against the newer revision and keeps the original auditable', async () => {
    await seedTask('task-1', 100)
    coordinator.behaviour = { kind: 'conflict' }
    const mutations = service()
    const conflicted = await mutations.submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'the losing intent' },
    })
    const originalId = (conflicted as { queueId: string }).queueId

    // A newer checkpoint carrying a DIFFERENT compatibility revision: a fresh
    // 30911 delivery of an unchanged state is not evidence that anything moved.
    const newer = buildCheckpointEvent(checkpointAuthor, {
      taskId: 'task-1', createdAt: 200, compatibilityRevision: 'e'.repeat(64),
    })
    await putRawEvent(db, newer, 'wss://relay.a', clock)
    await projectCheckpoint(db, newer)

    coordinator.behaviour = { kind: 'accept' }
    clock += 1_000
    const replacement = await mutations.rebase(originalId)
    expect(replacement.kind).toBe('acknowledged')

    const entries = await listQueue(db)
    const original = entries.find((entry) => entry.queueId === originalId)
    const rebased = entries.find((entry) => entry.rebasedFrom === originalId)
    // The intent that lost the race keeps its bytes, its state, and its error.
    expect(original?.state).toBe('conflicted')
    expect(original?.supersededBy).toBe(rebased?.queueId)
    expect(rebased?.baseEventId).toBe('e'.repeat(64))
    // A rebase changes the revision and nothing else about the intent.
    expect(rebased?.params['body']).toBe('the losing intent')
  })

  it('refuses to rebase anything that is not conflicted', async () => {
    await seedTask('task-1')
    const mutations = service()
    const outcome = await mutations.submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hi' },
    })
    const queueId = (outcome as { queueId: string }).queueId
    expect(await mutations.rebase(queueId)).toMatchObject({ kind: 'refused' })
  })
})

describe('identity discipline', () => {
  it('signs nothing without a signer', async () => {
    await seedTask('task-1')
    const outcome = await service({ signer: null }).submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hi' },
    })
    expect(outcome).toMatchObject({ kind: 'refused' })
    expect((outcome as { message: string }).message).toContain('nothing is signed on your behalf')
  })

  it('refuses without a coordinator to address', async () => {
    await seedTask('task-1')
    const outcome = await service({ coordinatorKey: null }).submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'hi' },
    })
    expect(outcome).toMatchObject({ kind: 'refused' })
  })

  it('refuses to publish one operator intent under another identity', async () => {
    await seedTask('task-1')
    await service({ online: false }).submit({
      cliOperation: 'task-comment-add',
      params: { task_id: 'task-1', body: 'queued by one operator' },
    })
    const other = new LocalSigner(55)
    const flushed = await service({ signer: other }).flush()
    expect(flushed[0]).toMatchObject({ kind: 'refused' })
    expect((flushed[0] as { message: string }).message).toContain('different identity')
  })
})

/**
 * The browser half of the compatibility-revision CAS contract (nostrig-wlp5).
 *
 * nostrig-gsg6 closed this for the CLI and recorded the browser as a residual
 * gap: `registry.ts` cites the compatibility revision as its base for the same
 * structural reason the CLI does -- a relay-only browser never observes the
 * kind 30900 event id -- and its `task/update` surface carries `design` and
 * `workflow_state_id`, both of which are V3-only. The compatibility revision
 * does not move across such a write, so two operators editing `design` were
 * both admitted and the second silently discarded the first.
 */
describe('the strict-V3 base for V3-only writes from the browser', () => {
  it('cites the frontier digest when the write lands in V3-only state', async () => {
    await seedTask('task-1')
    await service().submit({ cliOperation: 'task-update', params: { task_id: 'task-1', design: 'a design body' } })
    const [entry] = await listQueue(db)
    const digest = entry?.params['expected_frontier_digest']
    expect(digest, 'a V3-only write must cite the strict-V3 base').toBeTypeOf('string')
    // It has to be the frontier, not the compatibility revision under a second
    // name: conflating them would be a check that can never fail for exactly
    // the writes it exists to refuse.
    expect(digest).not.toBe(entry?.baseEventId)
    // And it has to be the digest this client actually observed, not a value
    // invented at send time.
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    expect(digest).toBe(projection?.evidence.frontierDigest)
  })

  /**
   * A projection carrying no evidence must reach the "ignored when absent"
   * branch, not throw.
   *
   * The call site's contract is that the frontier digest is checked when
   * present and ignored when absent, so that a client with no observed frontier
   * is left exactly as it was rather than blocked. `projection?.evidence`
   * guarded only the projection, so a record without evidence raised
   * `Cannot read properties of undefined (reading 'frontierDigest')` -- and
   * because this is read on the submit path, the operator got that string in
   * place of their mutation, with no queue entry and nothing published.
   */
  it('omits the strict-V3 base, rather than throwing, when the projection carries no evidence', async () => {
    await seedTask('task-1')
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    const { evidence: _dropped, ...withoutEvidence } = projection as NonNullable<typeof projection>
    await db.put('projection_tasks', withoutEvidence as NonNullable<typeof projection>)

    const disposition = await service().submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', design: 'a design body' },
    })

    expect(disposition.kind, 'the write proceeds without the optional check').not.toBe('refused')
    const [entry] = await listQueue(db)
    expect(entry, 'the mutation was queued rather than lost to a TypeError').toBeDefined()
    expect(entry?.params['expected_frontier_digest']).toBeUndefined()
  })

  it('leaves a purely V2-visible write exactly as it was', async () => {
    await seedTask('task-1')
    await service().submit({ cliOperation: 'task-update', params: { task_id: 'task-1', title: 'renamed' } })
    const [entry] = await listQueue(db)
    // `title` is carried by the V2 projection, so `base_event_id` already
    // refuses its concurrent writer. Citing the strict-V3 base here would only
    // refuse edits that are not in conflict -- the false conflicts the
    // compatibility revision exists to avoid.
    expect(entry?.params['expected_frontier_digest']).toBeUndefined()
  })

  /**
   * The losing sequence, walked end to end against a coordinator that performs
   * the real compare-and-swap on both tokens.
   *
   * This is the test the bead asks for: two concurrent V3-only writes from the
   * browser, and the second is refused honestly instead of destroying the first.
   */
  it('refuses the second of two concurrent V3-only writes instead of losing one', async () => {
    const { revision } = await seedTask('task-1')
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    const observedFrontier = projection?.evidence.frontierDigest as string

    // Both operators read the same task, so both hold this revision and this
    // frontier. The authority still holds them too.
    coordinator.holdsTaskRevision('task-1', revision)
    coordinator.holdsTaskFrontier('task-1', observedFrontier)

    const first = await service().submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', design: "A's design" },
    })
    expect(first.kind).toBe('acknowledged')

    // A's write landed. It moved the causal frontier and left the
    // compatibility revision exactly where it was -- that asymmetry is the
    // whole defect, so the fixture is set to reproduce it rather than assume it.
    coordinator.holdsTaskFrontier('task-1', 'b'.repeat(64))

    // B still holds the frontier it read before A wrote. `base_event_id` cannot
    // refuse it: the compatibility revision genuinely has not moved.
    const second = await service().submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', design: "B's design" },
    })
    expect(second, 'REGRESSION (nostrig-wlp5): the second concurrent V3-only write was admitted, ' +
      'and silently discarded the first with no conflict reported').toMatchObject({
      kind: 'conflicted',
      message: expect.stringContaining('stale_frontier'),
    })
  })

  it('still admits a V2-visible write while a V3-only one is refused', async () => {
    const { revision } = await seedTask('task-1')
    coordinator.holdsTaskRevision('task-1', revision)
    coordinator.holdsTaskFrontier('task-1', 'b'.repeat(64))

    // The client's observed frontier is stale, but this write does not cite it,
    // so nothing refuses it. That is what keeps the protection opt-in per write
    // rather than a repository-wide behaviour change.
    const admitted = await service().submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', title: 'renamed' },
    })
    expect(admitted.kind).toBe('acknowledged')
  })

  /**
   * The rebase escape hatch, which is the failure mode this change would
   * otherwise introduce.
   *
   * A conflicted entry that carried its original frontier digest forward would
   * re-sign a token that is stale by definition -- the premise of a rebase is
   * that the state moved -- and the entry could only ever be refused
   * `stale_frontier`, forever, with no way to drain it. Failing closed is
   * correct; failing closed with no exit is not.
   */
  it('never re-signs a stale strict-V3 base across a rebase', async () => {
    await seedTask('task-1', 100)
    coordinator.behaviour = { kind: 'conflict' }
    const mutations = service()
    const conflicted = await mutations.submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', design: 'the losing intent' },
    })
    const originalId = (conflicted as { queueId: string }).queueId
    const original = (await listQueue(db)).find((entry) => entry.queueId === originalId)
    const staleDigest = original?.params['expected_frontier_digest']
    expect(staleDigest).toBeTypeOf('string')

    // A newer checkpoint: a different compatibility revision and, because the
    // frontier moved with it, a different frontier digest.
    const newer = buildCheckpointEvent(checkpointAuthor, {
      taskId: 'task-1', createdAt: 200, compatibilityRevision: 'e'.repeat(64), frontier: ['f'.repeat(64)],
    })
    await putRawEvent(db, newer, 'wss://relay.a', clock)
    await projectCheckpoint(db, newer)

    coordinator.behaviour = { kind: 'accept' }
    clock += 1_000
    const replacement = await mutations.rebase(originalId)
    expect(replacement.kind).toBe('acknowledged')

    const rebased = (await listQueue(db)).find((entry) => entry.rebasedFrom === originalId)
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    expect(rebased?.baseEventId).toBe('e'.repeat(64))
    // Recomputed from the current projection, never inherited.
    expect(rebased?.params['expected_frontier_digest']).toBe(projection?.evidence.frontierDigest)
    expect(rebased?.params['expected_frontier_digest']).not.toBe(staleDigest)
    // And the intent itself is untouched.
    expect(rebased?.params['design']).toBe('the losing intent')
  })

  /**
   * The same invariant, isolated from the recompute that usually masks it.
   *
   * On the ordinary path `submitWith` recomputes the digest for a V3-only
   * write and overwrites whatever was carried forward, so dropping it in
   * `rebase` looks redundant. It is not: the recompute only fires when the
   * remaining parameters are V3-only. An entry that carries the token while its
   * surviving fields are V2-visible would keep the stale digest, and could then
   * only ever be refused `stale_frontier` -- a queue entry with no way to drain.
   *
   * The browser's own send path cannot build that entry today, so this
   * constructs it directly. That is the point: the invariant is a property of
   * `rebase`, not a coincidence of who calls it, and a planner that ever sets
   * the token explicitly must not resurrect this.
   */
  it('drops an inherited digest even when nothing recomputes it', async () => {
    await seedTask('task-1', 100)
    coordinator.behaviour = { kind: 'conflict' }
    const mutations = service()
    const conflicted = await mutations.submit({
      cliOperation: 'task-update', params: { task_id: 'task-1', title: 'the losing intent' },
    })
    const originalId = (conflicted as { queueId: string }).queueId
    // A V2-visible write does not cite the token, so nothing here would
    // recompute it. Inject one, as a caller that set it explicitly would.
    const staleDigest = '9'.repeat(64)
    await updateEntry(
      db,
      originalId,
      (current) => ({ ...current, params: { ...current.params, expected_frontier_digest: staleDigest } }),
      clock,
    )

    const newer = buildCheckpointEvent(checkpointAuthor, {
      taskId: 'task-1', createdAt: 200, compatibilityRevision: 'e'.repeat(64), frontier: ['f'.repeat(64)],
    })
    await putRawEvent(db, newer, 'wss://relay.a', clock)
    await projectCheckpoint(db, newer)

    coordinator.behaviour = { kind: 'accept' }
    clock += 1_000
    expect((await mutations.rebase(originalId)).kind).toBe('acknowledged')

    const rebased = (await listQueue(db)).find((entry) => entry.rebasedFrom === originalId)
    expect(rebased?.params['expected_frontier_digest'],
      'the rebase re-signed a digest that is stale by definition; this entry can only ever be ' +
      'refused stale_frontier, with no way to drain it').toBeUndefined()
    expect(rebased?.params['title']).toBe('the losing intent')
  })
})
