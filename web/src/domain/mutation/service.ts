import { buildContextVMIntent, KIND_CONTEXTVM_INTENT, type BuiltIntent } from './contextvm'
import { wrapContextVMIntent } from './nip59'
import { checkQueueEligibility, descriptorFor, refusalMessage, writesV3OnlyFields } from './registry'
import {
  FROZEN_STATES,
  enqueue,
  getEntry,
  linkRebase,
  newQueueId,
  pendingEntries,
  proveMaterialized,
  updateEntry,
  type QueueEntry,
  type QueuePresentationHint,
} from './queue'
import { submitMutation, type Publisher } from './transport'
import type { Signer } from '../auth/signer'
import type { ManifestDatabase } from '../store/schema'
import type { JsonValue } from '../wire/types'

function definedParams(
  params: Readonly<Record<string, JsonValue | undefined>>,
): Record<string, JsonValue> {
  const output: Record<string, JsonValue> = {}
  for (const key of Object.keys(params).sort()) {
    const value = params[key]
    if (value !== undefined) {
      output[key] = value
    }
  }
  return output
}

/**
 * The mutation service.
 *
 * It is the one place that decides what happens to a caller's intent, and it
 * refuses in more cases than it accepts. That asymmetry is the design: a client
 * that accepted work it could not deliver would be telling an operator that
 * something happened which has not, and no amount of later reconciliation
 * repairs that.
 */

export interface MutationRequest {
  readonly cliOperation: string
  readonly params: Readonly<Record<string, JsonValue | undefined>>
  /** Reviewed scalar context for a presentation-only pending-intent overlay. */
  readonly presentation?: QueuePresentationHint
  /** The task this addresses, for CAS and materialization proof. */
  readonly resourceId?: string | null
  /** Refuse before signing if the locally observed task revision has moved. */
  readonly expectedBaseEventId?: string
}

export type MutationDisposition =
  | { readonly kind: 'acknowledged'; readonly queueId: string; readonly result: string | null }
  | { readonly kind: 'queued'; readonly queueId: string }
  | { readonly kind: 'conflicted'; readonly queueId: string; readonly message: string }
  | { readonly kind: 'rejected'; readonly queueId: string; readonly message: string }
  | { readonly kind: 'ambiguous'; readonly queueId: string; readonly reason: string }
  /** Refused before anything was signed or published. */
  | { readonly kind: 'refused'; readonly message: string }

export interface MutationTransportReceipt {
  readonly queueId: string
  readonly phase: 'signed' | 'publishing' | 'published' | 'acknowledged' | 'conflicted' | 'rejected'
  readonly at: number
  readonly presentation?: QueuePresentationHint
}

export interface MutationServiceOptions {
  readonly db: ManifestDatabase
  readonly repository: string
  readonly coordinator: string | null
  readonly signer: Signer | null
  readonly publisher: Publisher | null
  readonly online: () => boolean
  readonly now: () => number
  readonly timeoutMs?: number
  readonly randomSeconds?: () => number
  readonly ephemeralSecret?: Uint8Array
  readonly onReceipt?: (receipt: MutationTransportReceipt) => void
}

export class MutationService {
  private readonly options: MutationServiceOptions

  constructor(options: MutationServiceOptions) {
    this.options = options
  }

  /**
   * Reads the CAS base revision from this client's own projection.
   *
   * The base is the *compatibility revision* of the state this client observed:
   * the material revision of the V2 projection, which is what a V3 checkpoint
   * publishes and what the coordinator recomputes from its own authoritative
   * state before comparing. It is deliberately not `sourceEventId`. That field
   * names the kind 30911 checkpoint event this projection was decoded *from*,
   * which is a fact about delivery rather than about the revision, and it lives
   * in a vocabulary the coordinator's compare-and-swap does not speak: the
   * coordinator holds no 30911 id to compare it against, so citing it was
   * refused `stale_revision` on every task mutation this client has ever sent.
   *
   * A relay-only V3 browser structurally cannot cite the other accepted
   * vocabulary -- the kind 30900 V2 event id -- because it never ingests that
   * kind at all. The compatibility revision is the one name for this revision
   * that both surfaces can compute and both surfaces agree on, and cross-
   * language equality of it is pinned by the shared materializer vectors.
   *
   * A command with no base, or with a guessed one, is a lost update waiting to
   * happen: the coordinator would apply it to whatever is current, which is not
   * what the person who wrote it saw.
   */
  async baseRevision(taskId: string): Promise<string | null> {
    const projection = await this.options.db.get('projection_tasks', [this.options.repository, taskId])
    const revision = projection?.compatibilityRevision
    // An empty revision is not a revision. Returning it would send `base_event_id: ""`,
    // which the coordinator reads as "no base" rather than as the refusal it is.
    return revision === undefined || revision === '' ? null : revision
  }

  /**
   * Reads the strict-V3 base -- the causal frontier digest -- from this
   * client's own projection.
   *
   * `baseRevision` above is the compatibility revision, and by contract that
   * revision does not move when a mutation writes only V3-only state. This
   * client's `task/update` surface includes `design` and `workflow_state_id`,
   * both of which are exactly that. So two operators who both read a task and
   * both edit `design` hold the same `base_event_id`, both are admitted, and
   * the second write causally descends from the first and discards it as a
   * last-writer-wins register -- with no conflict record, because it is not
   * concurrent with the first, it supersedes it.
   *
   * The frontier digest is the token that does move on every operation,
   * including the ones the compatibility revision ignores. This client already
   * tracks it: `projection.evidence.frontierDigest` is maintained in lockstep
   * with `compatibilityRevision` by both projection paths -- taken from the
   * signed checkpoint when the projection is checkpoint-only, and recomputed
   * from the observed frontier when operations have been folded on top. Reading
   * both from the same record is what makes the pair describe one observed
   * state rather than two.
   *
   * See docs/designs/compatibility-revision-cas-contract.md.
   */
  async frontierDigest(taskId: string): Promise<string | null> {
    const projection = await this.options.db.get('projection_tasks', [this.options.repository, taskId])
    // `evidence` is optional-chained as well as `projection`. The caller's
    // contract, stated at the call site, is "checked when present and ignored
    // when absent" -- and a projection record without evidence must reach that
    // ignored branch as `null`, not throw a TypeError that surfaces to an
    // operator as `Cannot read properties of undefined (reading
    // 'frontierDigest')` in place of the mutation they asked for.
    const digest = projection?.evidence?.frontierDigest
    // An empty digest is not a digest, and sending one would be a check the
    // coordinator ignores while the caller believes it is protected.
    return digest === undefined || digest === '' ? null : digest
  }

  async submit(request: MutationRequest): Promise<MutationDisposition> {
    return this.submitWith(request, null)
  }

  private async submitWith(
    request: MutationRequest,
    rebasedFrom: string | null,
  ): Promise<MutationDisposition> {
    const { signer, coordinator } = this.options
    if (signer === null) {
      return { kind: 'refused', message: 'a signing identity is required; nothing is signed on your behalf' }
    }
    if (coordinator === null) {
      return { kind: 'refused', message: 'no coordinator is configured to address this command to' }
    }

    let descriptor
    try {
      descriptor = descriptorFor(request.cliOperation)
    } catch (error) {
      return { kind: 'refused', message: (error as Error).message }
    }

    const params: Record<string, JsonValue | undefined> = {
      repo_addr: this.options.repository,
      ...request.params,
    }
    if (descriptor.revision === 'task') {
      const taskId = typeof params['task_id'] === 'string' ? params['task_id'] : null
      if (taskId === null) {
        return { kind: 'refused', message: `${descriptor.cliOperation} requires task_id` }
      }
      const base = await this.baseRevision(taskId)
      if (base === null) {
        // Without an observed checkpoint there is no revision to compare
        // against, and a command built on nothing is not a compare-and-swap.
        return {
          kind: 'refused',
          message: 'no observed checkpoint for this task, so there is no revision to build against',
        }
      }
      if (request.expectedBaseEventId !== undefined && base !== request.expectedBaseEventId) {
        return {
          kind: 'refused',
          message: 'the task moved after this conflict resolution was planned; refresh before signing',
        }
      }
      params['base_event_id'] = base
      // A write that lands in V3-only state cites the strict-V3 base as well.
      // The compatibility revision above does not move across such a write, so
      // on its own it would admit a concurrent one and let the later write
      // discard the earlier with no conflict reported. This is the same
      // condition the CLI uses, on the same token.
      //
      // Checked when present and ignored when absent, so a client with no
      // observed frontier is left exactly as it was rather than being blocked:
      // refusing here would withhold a write to add a protection the caller
      // never had, which trades a rare silent loss for a certain outright one.
      if (writesV3OnlyFields(request.params)) {
        const digest = await this.frontierDigest(taskId)
        if (digest !== null) {
          params['expected_frontier_digest'] = digest
        }
      }
    }

    const offline = !this.options.online() || this.options.publisher === null
    const eligibility = checkQueueEligibility(request.cliOperation, params)
    if (offline && !eligibility.queueable) {
      // The refusal is deterministic and it names the field. An operator can
      // act on "status cannot be updated offline"; they cannot act on silence.
      return { kind: 'refused', message: refusalMessage(eligibility.refusal) }
    }

    let intent: BuiltIntent
    try {
      intent = buildContextVMIntent({
        cliOperation: request.cliOperation,
        recipient: coordinator,
        params,
        callerPubkey: signer.pubkey,
        nowMs: this.options.now(),
      })
    } catch (error) {
      return { kind: 'refused', message: (error as Error).message }
    }

    const envelope = await wrapContextVMIntent(signer, coordinator, intent.rumor, {
      nowMs: this.options.now(),
      ...(this.options.randomSeconds === undefined ? {} : { randomSeconds: this.options.randomSeconds }),
      ...(this.options.ephemeralSecret === undefined ? {} : { ephemeralSecret: this.options.ephemeralSecret }),
    })

    const now = this.options.now()
    const entry: QueueEntry = {
      queueId: newQueueId(intent.rumor.id),
      cliOperation: request.cliOperation,
      method: intent.method,
      repository: this.options.repository,
      resourceId: request.resourceId ?? (typeof params['task_id'] === 'string' ? params['task_id'] : null),
      baseEventId: typeof params['base_event_id'] === 'string' ? params['base_event_id'] : null,
      correlationId: intent.correlationId,
      requestEventId: intent.rumor.id,
      requestCreatedAt: intent.rumor.created_at,
      params: definedParams(params),
      ...(request.presentation === undefined ? {} : { presentation: request.presentation }),
      wrapEventId: envelope.wrap.id,
      wrap: envelope.wrap,
      signerPubkey: signer.pubkey,
      recipient: coordinator,
      state: 'pending',
      attempts: 0,
      createdAt: now,
      updatedAt: now,
      error: null,
      errorCode: null,
      supersededBy: null,
      rebasedFrom,
      ambiguous: false,
    }
    await enqueue(this.options.db, entry)
    this.receipt(entry.queueId, 'signed', entry.presentation)

    if (offline) {
      return { kind: 'queued', queueId: entry.queueId }
    }
    return this.publish(entry)
  }

  /**
   * Publishes one stored entry.
   *
   * It republishes the stored bytes and never rebuilds them: a rebuilt request
   * would carry a new event id, and a coordinator that had already accepted the
   * first would apply the mutation twice.
   */
  private async publish(entry: QueueEntry): Promise<MutationDisposition> {
    const { signer, publisher } = this.options
    if (signer === null || publisher === null) {
      return { kind: 'queued', queueId: entry.queueId }
    }
    if (entry.signerPubkey !== signer.pubkey) {
      // One operator must never publish another's signed intent.
      return {
        kind: 'refused',
        message: 'this entry was signed by a different identity than the one now connected',
      }
    }
    // Only the fields correlation and the response window actually need. The
    // published bytes are `entry.wrap`; this is not a second copy of them.
    const command: BuiltIntent = {
      rumor: {
        kind: KIND_CONTEXTVM_INTENT,
        id: entry.requestEventId,
        pubkey: entry.signerPubkey,
        created_at: entry.requestCreatedAt,
        tags: [['p', entry.recipient]],
        content: '',
        sig: '0'.repeat(128),
      },
      correlationId: entry.correlationId,
      method: entry.method,
    }
    const now = this.options.now()
    await updateEntry(this.options.db, entry.queueId, (current) => ({ ...current, attempts: current.attempts + 1 }), now)
    this.receipt(entry.queueId, 'publishing', entry.presentation)

    const outcome = await submitMutation(publisher, signer, command, entry.wrap, {
      timeoutMs: this.options.timeoutMs ?? 30_000,
      onPublished: () => this.receipt(entry.queueId, 'published', entry.presentation),
    })

    switch (outcome.kind) {
      case 'acknowledged': {
        // Acknowledged is not materialized. The entry stays `published` until
        // this client's own projection proves the acknowledged revision.
        await updateEntry(
          this.options.db,
          entry.queueId,
          (current) => ({ ...current, state: 'published', error: null, ambiguous: false }),
          now,
        )
        this.receipt(entry.queueId, 'acknowledged', entry.presentation)
        return { kind: 'acknowledged', queueId: entry.queueId, result: outcome.response.result }
      }
      case 'refused': {
        const state = outcome.refusal === 'conflict' ? 'conflicted' : 'rejected'
        await updateEntry(
          this.options.db,
          entry.queueId,
          (current) => ({ ...current, state, error: outcome.message, errorCode: outcome.code }),
          now,
        )
        this.receipt(entry.queueId, state, entry.presentation)
        return state === 'conflicted'
          ? { kind: 'conflicted', queueId: entry.queueId, message: outcome.message }
          : { kind: 'rejected', queueId: entry.queueId, message: outcome.message }
      }
      case 'ambiguous':
        await updateEntry(
          this.options.db,
          entry.queueId,
          (current) => ({ ...current, ambiguous: true, error: outcome.reason }),
          now,
        )
        return { kind: 'ambiguous', queueId: entry.queueId, reason: outcome.reason }
    }
  }

  private receipt(queueId: string, phase: MutationTransportReceipt['phase'], presentation?: QueuePresentationHint): void {
    this.options.onReceipt?.({ queueId, phase, at: this.options.now(), ...(presentation === undefined ? {} : { presentation }) })
  }

  /**
   * Flushes everything still owing an outcome.
   *
   * Frozen entries are skipped, never retried silently: a conflict that
   * republished itself on every reconnect would keep losing the same race
   * without anybody being told.
   */
  async flush(): Promise<MutationDisposition[]> {
    const dispositions: MutationDisposition[] = []
    for (const entry of await pendingEntries(this.options.db)) {
      if (FROZEN_STATES.has(entry.state)) {
        continue
      }
      if (entry.state === 'published') {
        const proven = await proveMaterialized(this.options.db, entry, this.options.now())
        if (proven !== undefined) {
          continue
        }
        // Acknowledged but unproven: republishing the identical bytes is safe,
        // and the coordinator recognizes the same command rather than a second.
      }
      dispositions.push(await this.publish(entry))
    }
    return dispositions
  }

  /** Re-checks the local projection and converges acknowledged entries. */
  async reconcile(): Promise<number> {
    let proven = 0
    for (const entry of await pendingEntries(this.options.db)) {
      if (entry.state !== 'published') {
        continue
      }
      if ((await proveMaterialized(this.options.db, entry, this.options.now())) !== undefined) {
        proven += 1
      }
    }
    return proven
  }

  /**
   * Rebases a conflicted entry onto the current revision.
   *
   * This re-signs, which is exactly why it is explicit rather than automatic: a
   * conflict means the authority moved past the revision the caller looked at,
   * and silently re-signing against a state they never saw would submit an
   * intent they never formed.
   */
  async rebase(queueId: string): Promise<MutationDisposition> {
    const entry = await getEntry(this.options.db, queueId)
    if (entry === undefined) {
      return { kind: 'refused', message: `no queued mutation ${queueId}` }
    }
    if (entry.state !== 'conflicted') {
      return { kind: 'refused', message: 'only a conflicted entry can be rebased' }
    }
    if (entry.resourceId === null || entry.baseEventId === null) {
      // Creates and memory writes carry no revision, so they cannot be rebased.
      return { kind: 'refused', message: 'this mutation carries no revision, so it cannot be rebased; submit it again' }
    }
    const base = await this.baseRevision(entry.resourceId)
    if (base === null || base === entry.baseEventId) {
      return { kind: 'refused', message: 'no newer observed revision to rebase onto' }
    }
    // The original parameters, minus the routing fields `submit` recomputes:
    // a rebase changes the base revision and nothing else about the intent.
    const params: Record<string, JsonValue | undefined> = { ...entry.params }
    delete params['base_event_id']
    delete params['repo_addr']
    // The strict-V3 base is never inherited across a rebase. The digest this
    // entry carries described the frontier the operator originally built on,
    // and the whole premise of a rebase is that the state has moved since --
    // so re-signing the old digest would produce an entry that can only ever be
    // refused `stale_frontier`, with no way to drain it. Failing closed is
    // correct; failing closed with no exit is not.
    //
    // It is dropped rather than replaced here because `submitWith` recomputes
    // it from this client's current projection on exactly the condition it used
    // the first time -- the same treatment `base_event_id` already gets two
    // lines above. The CLI makes this an explicit operator flag instead,
    // because it has no local projection to recompute from.
    delete params['expected_frontier_digest']
    const replacement = await this.submitWith(
      { cliOperation: entry.cliOperation, params, resourceId: entry.resourceId, presentation: entry.presentation },
      entry.queueId,
    )
    if (replacement.kind === 'refused') {
      return replacement
    }
    const next = await getEntry(this.options.db, replacement.queueId)
    if (next !== undefined) {
      await linkRebase(this.options.db, entry.queueId, next, this.options.now())
    }
    return replacement
  }
}
