import { notificationGiftWrapFilters } from '../relay/filter-plan'
import { newFilterSet, type FilterSet } from '../nostr/filter'
import { KIND_STORED_GIFT_WRAP, KIND_EPHEMERAL_GIFT_WRAP, giftWrapSince, matchContextVMResponse, classifyRefusal, type BuiltIntent, type ContextVMResponseBody, type RemoteRefusal } from './contextvm'
import { unwrapGiftWrap } from './nip59'
import type { Signer } from '../auth/signer'
import type { NostrEvent } from '../wire/nostr-event'

/**
 * Publishing a command and hearing back.
 *
 * The order is the contract and it does not vary: prepare the response waiter,
 * *then* publish. An acknowledgement that arrives immediately cannot be missed
 * this way, and a waiter opened afterwards would routinely miss the fastest
 * responses -- which look identical to a timeout.
 *
 * The response subscription asks for gift wraps addressed to the caller since
 * the command's timestamp *minus the randomization window*, never since the
 * command itself. NIP-59 stamps the wrap into the past, so a naive `since`
 * finds nothing and reports a definitive rejection as an ambiguous timeout.
 */

export type PublishOutcome =
  | { readonly kind: 'accepted'; readonly relays: readonly string[] }
  | { readonly kind: 'refused'; readonly reason: string }
  | { readonly kind: 'ambiguous'; readonly relays: readonly string[]; readonly reason: string }

export interface Publisher {
  publish(event: NostrEvent): Promise<PublishOutcome>
  subscribe(set: FilterSet, onEvent: (event: NostrEvent) => void): () => void
}

export type MutationOutcome =
  | { readonly kind: 'acknowledged'; readonly response: ContextVMResponseBody; readonly responseEventId: string }
  | { readonly kind: 'refused'; readonly refusal: RemoteRefusal; readonly message: string; readonly code: number }
  | { readonly kind: 'ambiguous'; readonly reason: string }

export interface AwaitOptions {
  readonly timeoutMs: number
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  /** Presentation transport signal only; it never changes mutation state. */
  readonly onPublished?: () => void
}

export function responseFilterSet(caller: string, commandCreatedAt: number): FilterSet {
  // Both stored and ephemeral wraps: a coordinator may answer with either, and
  // asking for only one is a timeout waiting to happen.
  return newFilterSet('private_notifications', [
    {
      kinds: [KIND_STORED_GIFT_WRAP, KIND_EPHEMERAL_GIFT_WRAP],
      tags: { p: [caller] },
      since: giftWrapSince(commandCreatedAt),
    },
  ])
}

/** The recipient-only stream identity, reused so evidence stays comparable. */
export function callerInboxFilterSet(caller: string): FilterSet {
  return notificationGiftWrapFilters(caller, {})
}

/**
 * Publishes one already-signed envelope and waits for the correlated response.
 *
 * A partial publish is ambiguous, not a failure: some relay may already hold the
 * command, so claiming it failed would invite a caller to submit it twice.
 */
export async function submitMutation(
  publisher: Publisher,
  signer: Signer,
  command: BuiltIntent,
  wrap: NostrEvent,
  options: AwaitOptions,
): Promise<MutationOutcome> {
  const setTimeoutFn = options.setTimeoutFn ?? globalThis.setTimeout
  const clearTimeoutFn = options.clearTimeoutFn ?? globalThis.clearTimeout

  let settle: ((outcome: MutationOutcome) => void) | null = null
  const answered = new Promise<MutationOutcome>((resolve) => {
    settle = resolve
  })

  const pending: Promise<void>[] = []
  const unsubscribe = publisher.subscribe(
    responseFilterSet(signer.pubkey, command.rumor.created_at),
    (event) => {
      pending.push(
        (async () => {
          const rumor = await unwrapGiftWrap(signer, event)
          if (rumor === null) {
            return
          }
          const response = matchContextVMResponse(command, rumor)
          if (response === null || settle === null) {
            return
          }
          const resolve = settle
          settle = null
          if (response.error !== null) {
            resolve({
              kind: 'refused',
              refusal: classifyRefusal(response.error.message, response.error.code, response.error.data),
              message: response.error.message,
              code: response.error.code,
            })
            return
          }
          resolve({ kind: 'acknowledged', response, responseEventId: rumor.id })
        })(),
      )
    },
  )

  try {
    const published = await publisher.publish(wrap)
    if (published.kind === 'refused') {
      return { kind: 'ambiguous', reason: published.reason }
    }
    if (published.kind === 'ambiguous') {
      // Some relay accepted it. The command may run; saying it failed would be
      // wrong in the one direction that causes a duplicate submission.
      options.onPublished?.()
      return { kind: 'ambiguous', reason: published.reason }
    }
    options.onPublished?.()

    const timer = setTimeoutFn(() => {
      if (settle !== null) {
        const resolve = settle
        settle = null
        resolve({ kind: 'ambiguous', reason: 'no response before the timeout' })
      }
    }, options.timeoutMs)
    const outcome = await answered
    clearTimeoutFn(timer as never)
    return outcome
  } finally {
    unsubscribe()
    await Promise.allSettled(pending)
  }
}
