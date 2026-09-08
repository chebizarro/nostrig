/**
 * The browser surface of the two-surface convergence proof.
 *
 * This file is a HARNESS, not a second implementation, and the distinction is
 * the whole value of the test. Everything that decides anything here is
 * imported from `web/src`: the queue, the mutation service, the registry
 * eligibility check, the NIP-59 envelope, the relay pool and its real
 * WebSocket, the relay publisher, the IndexedDB schema, and the materializer.
 * What this file contributes is a page-level remote control -- an object on
 * `window` a Playwright driver can call -- and a signing key.
 *
 * If a reader wants to know whether the browser really ran the queue drain,
 * the answer is in the imports: `MutationService.flush` is the product's own
 * flush, called on a service whose publisher is the product's `RelayPublisher`
 * over the product's `RelayPool` over a genuine browser `WebSocket` to a Go
 * relay process. Nothing in the publish path is stubbed. The one thing this
 * harness supplies that a shipped page gets from a browser extension is the
 * NIP-07 provider, and it supplies it as a real NIP-07 provider -- schnorr
 * signatures over the real event id, real NIP-44 conversation keys -- which is
 * exactly the contract an extension fulfils.
 */
import { bytesToHex, hexToBytes } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { nip44 } from 'nostr-tools'

import { connectNip07, type Signer, type UnsignedEvent } from '../../../../../web/src/domain/auth/signer'
import { MutationService } from '../../../../../web/src/domain/mutation/service'
import { listQueue, type QueueEntry } from '../../../../../web/src/domain/mutation/queue'
import { checkQueueEligibility } from '../../../../../web/src/domain/mutation/registry'
import { RelayPool } from '../../../../../web/src/domain/relay/pool'
import { RelayPublisher } from '../../../../../web/src/domain/relay/publisher'
import { webSocketFactory } from '../../../../../web/src/domain/relay/socket'
import { newFilterSet } from '../../../../../web/src/domain/nostr/filter'
import { openManifestDatabase, type ManifestDatabase } from '../../../../../web/src/domain/store/schema'
import {
  applyEvent,
  comments,
  createMaterializer,
  frontier,
  materializedTask,
  stateInfo,
  v2CompatibilityRevision,
  type MaterializerState,
} from '../../../../../web/src/domain/materializer'
import { computeEventId } from '../../../../../web/src/domain/nostr/serialize'
import { encodeGoJson } from '../../../../../web/src/domain/wire/canonical-json'
import { sha256HexOfString } from '../../../../../web/src/domain/wire/digest'
import type { NostrEvent } from '../../../../../web/src/domain/wire/nostr-event'
import type { JsonValue } from '../../../../../web/src/domain/wire/types'

const ZERO_ID = '0'.repeat(64)
const ZERO_SIG = '0'.repeat(128)

/** What one fold of this surface reports back to the Go half of the scenario. */
interface FoldReport {
  readonly digest: string
  readonly frontier: string[]
  readonly applied: number
  /** The kind 30911 checkpoint this projection was decoded from, or null. */
  readonly sourceEventId: string | null
  /** The compare-and-swap base: the material revision of the folded V2 projection. */
  readonly baseRevision: string
  /** Folded comment count, reported the way the Go surface reports `len(task.Comments())`. */
  readonly commentCount: number
}

interface Config {
  readonly relay: string
  readonly repository: string
  readonly coordinator: string
  readonly secret: string
  readonly taskId: string
  readonly protocolVersion: string
  readonly materializerVersion: string
}

/**
 * A real NIP-07 provider, installed on `window` the way an extension installs
 * itself.
 *
 * It is the harness's only concession, and it concedes nothing about the
 * product: the page still reaches its signer through `connectNip07`, still
 * never sees the secret, and still receives only signatures -- which is the
 * property a NIP-07 extension actually provides.
 */
function installNip07(secretHex: string): void {
  const secret = hexToBytes(secretHex)
  const pubkey = bytesToHex(schnorr.getPublicKey(secret))
  ;(globalThis as unknown as { nostr?: unknown }).nostr = {
    async getPublicKey(): Promise<string> {
      return pubkey
    },
    async signEvent(event: UnsignedEvent): Promise<NostrEvent> {
      const unsigned: NostrEvent = {
        kind: event.kind,
        id: ZERO_ID,
        pubkey,
        created_at: event.created_at,
        tags: event.tags as readonly (readonly string[])[],
        content: event.content,
        sig: ZERO_SIG,
      }
      const id = computeEventId(unsigned)
      return { ...unsigned, id, sig: bytesToHex(schnorr.sign(id, secret)) }
    },
    nip44: {
      async encrypt(peer: string, plaintext: string): Promise<string> {
        return nip44.encrypt(plaintext, nip44.getConversationKey(secret, peer))
      },
      async decrypt(peer: string, ciphertext: string): Promise<string> {
        return nip44.decrypt(ciphertext, nip44.getConversationKey(secret, peer))
      },
    },
  }
}

class BrowserSurface {
  private config!: Config
  private db!: ManifestDatabase
  private signer!: Signer
  private pool!: RelayPool
  private publisher!: RelayPublisher
  private service!: MutationService
  private observed: NostrEvent[] = []

  /** Boots the page's stack against the Go relay. */
  async start(config: Config): Promise<{ pubkey: string }> {
    this.config = config
    installNip07(config.secret)
    this.signer = await connectNip07(globalThis as never)
    this.db = await openManifestDatabase(`convergence-${config.taskId}`)

    // The pool routes relay traffic into the publisher and the publisher
    // writes into the pool. The cycle is closed by the closure rather than by
    // reaching into either object, so both are constructed exactly as the
    // application constructs them.
    this.pool = new RelayPool({
      relays: [config.relay],
      socketFactory: webSocketFactory,
      onEvent: (event) => this.publisher?.handle(event),
      online: navigator.onLine,
    })
    this.publisher = new RelayPublisher({ pool: this.pool, okTimeoutMs: 8_000 })
    this.pool.connect()

    this.service = new MutationService({
      db: this.db,
      repository: config.repository,
      coordinator: config.coordinator,
      signer: this.signer,
      publisher: this.publisher,
      // Offline is the browser's own answer, not a harness flag. Playwright
      // takes the page offline at the network layer, so this reads what a
      // disconnected laptop reads and the socket really will not open.
      online: () => navigator.onLine,
      now: () => Date.now(),
      timeoutMs: 20_000,
    })
    return { pubkey: this.signer.pubkey }
  }

  /** Reports what the shared contract says about one operation, in the browser. */
  eligibility(cliOperation: string, params: Record<string, JsonValue>): unknown {
    return checkQueueEligibility(cliOperation, params)
  }

  /**
   * Reads this task's operations off the relay and folds them.
   *
   * The fold is the product's materializer, and the projection it writes is the
   * projection the mutation service reads its CAS base from -- so a command
   * this surface signs is built on a revision this surface genuinely observed.
   */
  async observe(timeoutMs = 8_000): Promise<FoldReport> {
    const set = newFilterSet('operations', [
      { kinds: [1900], tags: { a: [this.config.repository] } },
      { kinds: [30911], tags: { a: [this.config.repository] } },
    ])
    const seen = new Map<string, NostrEvent>()
    for (const event of this.observed) seen.set(event.id, event)
    const unsubscribe = this.publisher.subscribe(set, (event) => seen.set(event.id, event))
    const started = Date.now()
    let stableFor = 0
    let previous = -1
    while (Date.now() - started < timeoutMs) {
      await new Promise((resolve) => setTimeout(resolve, 150))
      if (seen.size === previous) {
        stableFor += 150
        if (stableFor >= 600 && seen.size > 0) break
      } else {
        stableFor = 0
        previous = seen.size
      }
    }
    unsubscribe()
    this.observed = [...seen.values()]
    return this.fold()
  }

  /** Folds the observed operations and commits the projection. */
  private async fold(): Promise<FoldReport> {
    const operations = this.observed
      .filter((event) => event.kind === 1900)
      .filter((event) => {
        try {
          return (JSON.parse(event.content) as { task_id?: string }).task_id === this.config.taskId
        } catch {
          return false
        }
      })
      .sort((left, right) =>
        left.created_at === right.created_at ? left.id.localeCompare(right.id) : left.created_at - right.created_at,
      )

    let state: MaterializerState = createMaterializer(
      { repository: this.config.repository, task_id: this.config.taskId },
      { protocol_version: this.config.protocolVersion, materializer_version: this.config.materializerVersion },
    )
    let applied = 0
    for (const event of operations) {
      const next = applyEvent(state, event, { outcome: 'allow', capabilities: ['mutation'] })
      state = next.state
      if (next.result.status === 'applied') applied += 1
    }
    const task = materializedTask(state)
    const currentFrontier = frontier(state)
    const info = stateInfo(state)
    const digest = projectionDigest(task, currentFrontier, info)

    // The CAS base is the coordinator's CHECKPOINT, not the last operation:
    // a command says "apply this to the revision I looked at", and the revision
    // a task has is the checkpoint the authority published for it.
    const checkpoint = this.observed
      .filter((event) => event.kind === 30911)
      .filter((event) => event.tags.some(([name, value]) => name === 'd' && (value ?? '').endsWith(`:${this.config.taskId}`)))
      .sort((left, right) => left.created_at - right.created_at)
      .pop()
    if (applied > 0 && checkpoint !== undefined) {
      await this.db.put('projection_tasks', {
        repository: this.config.repository,
        taskId: this.config.taskId,
        state: task,
        evidence: { coverage: 'complete', reasons: [], relays: [this.config.relay] } as never,
        conflicts: [],
        pendingOperations: [],
        foldSource: 'history' as never,
        foldCompleteness: 'complete' as never,
        operationFilterDigest: null,
        sourceEventId: checkpoint.id,
        sourceCreatedAt: checkpoint.created_at,
        // The product's own derivation, from the state this surface folded --
        // the same value `refoldRepositoryTasks` persists. It is emphatically
        // not the checkpoint event id: writing that here would hand the
        // mutation service a base in the wrong revision space and re-create
        // the defect this scenario exists to catch, inside the harness.
        compatibilityRevision: v2CompatibilityRevision(state),
        status: task.status,
        statusCategory: task.status_category,
        projectionVersion: 1,
      } as never)
    }
    return {
      digest,
      frontier: currentFrontier,
      applied,
      sourceEventId: checkpoint?.id ?? null,
      commentCount: comments(state).length,
      // Reported alongside the checkpoint id so the Go half of this scenario can
      // assert the two are DIFFERENT strings. That inequality is what makes the
      // regression guard meaningful: if they ever coincided, a client that sent
      // the wrong one would still pass.
      baseRevision: v2CompatibilityRevision(state),
    }
  }

  /** Submits one mutation through the product's mutation service. */
  async submit(cliOperation: string, params: Record<string, JsonValue>): Promise<unknown> {
    return this.service.submit({ cliOperation, params, resourceId: this.config.taskId })
  }

  /** The durable queue, as the product stores it. */
  async queue(): Promise<QueueEntry[]> {
    return listQueue(this.db)
  }

  /** Drains the queue: the product's own flush, over a real socket. */
  async flush(): Promise<unknown> {
    return this.service.flush()
  }

  /** Rebuilds the relay connection after the page comes back online. */
  reconnect(): void {
    this.pool.setOnline(true)
    this.pool.connect()
  }

  offline(): void {
    this.pool.setOnline(false)
  }

  /**
   * Corrupts one stored envelope byte-wise, so falsifiability is a property of
   * this test rather than a claim about it.
   */
  async corrupt(queueId: string): Promise<void> {
    const entries = await listQueue(this.db)
    const entry = entries.find((candidate) => candidate.queueId === queueId)
    if (entry === undefined) throw new Error(`no queued mutation ${queueId}`)
    const broken = { ...entry.wrap, content: `${entry.wrap.content}0` }
    await this.db.put('mutation_queue', { ...entry, wrap: broken } as never)
  }
}

/**
 * The projection digest.
 *
 * Both surfaces compute it over the same three facts in the same order and
 * encode them the way Go's `encoding/json` does, so equality here is byte
 * equality of a canonical encoding rather than two readers agreeing about a
 * lenient one.
 */
function projectionDigest(task: unknown, taskFrontier: readonly string[], info: unknown): string {
  return sha256HexOfString(
    encodeGoJson({ state: task as JsonValue, frontier: [...taskFrontier], state_info: info as JsonValue }),
  )
}

;(globalThis as unknown as { __convergence: BrowserSurface }).__convergence = new BrowserSurface()
