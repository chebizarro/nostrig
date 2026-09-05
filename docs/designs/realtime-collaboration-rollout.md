# Realtime collaboration rollout

Phase 3 realtime collaboration is complete. The browser remains a relay-only Nostr peer: it has no backend, API, CLI, or daemon fallback, and all semantic task state still comes from Worker-qualified relay results.

## Ephemeral task presence

Task presence uses kind `20900` and is deliberately non-authoritative.

- Sharing is session-only and defaults off.
- Events are relay-visible, recipient-addressed, and not confidential.
- Recipient derivation requires complete signed visibility evidence and refuses fewer than 1, more than 32, or incomplete recipients. It never truncates or broadcasts.
- Viewing refreshes no faster than every 30 seconds with a 75-second TTL. Typing refreshes no faster than every 5 seconds with a 15-second TTL.
- Hidden tabs stop refreshing. Ending typing sends no unsigned leave event.
- A signer refusal disables presence sharing for the session without affecting mutations.
- Multiple devices collapse to one root identity and typing takes precedence over viewing.
- Presence lives only in Worker memory. It never changes projections, counts, visibility, CAS, saved views, notification facts, freshness evidence, IndexedDB, or service-worker caches.
- `frontier` may request an ordinary rate-limited inclusive catch-up, but is never displayed and never advances a cursor, closes a gap, or asserts materialization.

The hermetic two-context acceptance is in [`../../web/e2e/realtime-collaboration.spec.ts`](../../web/e2e/realtime-collaboration.spec.ts), controlled by [`../../web/e2e/support/realtime-relay.ts`](../../web/e2e/support/realtime-relay.ts).

## Digest-continuous recovery

The logical durable filter digest is the cursor identity and is never replaced merely because a wire subscription reconnects.

1. A relay failure marks each existing active durable evidence row with `relay-disconnected`. Raw events, projections, high-water `(created_at,event_id)` tuples, filter digests, and prior EOSE instants remain intact.
2. The relay enters full-jitter exponential backoff: a 1-second base doubles to a 60-second cap. Offline pauses the timer; browser online resumes immediately.
3. Reconnect builds wire subscriptions from the current configuration generation. Their inclusive `since` is derived from the retained high-water tuple while their logical digest remains unchanged.
4. Existing event-id and high-water handling deduplicates replayed and equal-timestamp events.
5. The disconnect gap remains open until the replacement durable subscription reaches EOSE. Only then may freshness become complete and the attempt counter reset.
6. Configuration generation, AbortSignal, account/repository changes, relay removal, reconfiguration, and Worker shutdown invalidate old events, EOSE callbacks, subscriptions, and retry timers.
7. Presence reconnects under a volatile key with no evidence row or cursor. Lost ephemerals are not repository gaps and are republished only on the next permitted heartbeat.

Relay health reports socket facts only. “Connected” means a socket is subscribed; completeness, staleness, and gaps remain properties of `FreshnessEvidence`.

## Optimistic intent decision — **PARTIAL-by-design**

**Delivered:** immediate, inspectable pending-intent feedback for field changes, board moves, conflict resolutions, triage actions, and administrative actions. A board destination ghost is explicitly non-counting, while current certified values remain visible beside requested values.

**Not claimed:** speculative authoritative task state. Relay publication and coordinator ACK change overlay wording only. The overlay disappears only after ordinary relay observation and certified local folding materialize the canonical outcome.

**Reason:** kind `25910` commands are addressed ContextVM intents, not canonical task operations, and an ACK is not materialization. Treating either as a fact would let presentation bypass authorization, ordering, visibility, CAS, and the certified fold.

**Extension point:** speculative folding could be reconsidered only if a certified coordinator-equivalent operation-construction contract let the browser deterministically construct exactly the canonical operation that will later be observed, including its authority and causal inputs. No such contract is claimed here.

The fail-if-improved boundary is executable: [`../../web/src/domain/product-boundaries.test.ts`](../../web/src/domain/product-boundaries.test.ts) rejects pending-overlay imports from Worker facts, stores, materializers, saved-view evaluation, notifications, visibility/count modules, and CAS-adjacent semantic code. If a future certified construction contract makes stronger optimism safe, that assertion must fail and this PARTIAL-by-design declaration must be reviewed rather than silently weakened.

## Acceptance and closure

- Both NIP-07 and NIP-46 run the same two-fresh-context presence, disconnect/replay/EOSE, and pending-to-materialized board journey.
- Browser network routing denies every origin except the static application origin; the only recorded socket destination is the configured relay.
- Accessibility acceptance covers the presence roster, relay-health panel, non-counting ghost, keyboard behavior, and reduced-motion state.
- Corpus digest tests keep every existing certified corpus byte-identical.
