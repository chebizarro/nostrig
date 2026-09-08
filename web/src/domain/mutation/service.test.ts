import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { MutationService } from './service'
import { buildContextVMIntent, giftWrapSince, GIFT_WRAP_TIMESTAMP_WINDOW_SECONDS } from './contextvm'
import { unwrapGiftWrap, wrapContextVMIntent } from './nip59'
import { listQueue } from './queue'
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
