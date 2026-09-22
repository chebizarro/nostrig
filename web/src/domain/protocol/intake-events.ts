import type { IntakeRevision, IntakeRequest } from '../entities/intake-types';
import { firstTagValue, type NostrEvent } from '../wire/nostr-event';
import { parseStrictJson } from '../wire/canonical-json';
import { WireError } from '../wire/types';
import { assertPolicyCoordinate, KIND_COLLABORATION_ENTITY, parseDValue } from './coordinates';

function fail(message: string): never { throw new WireError('intake', message); }

/** Validates the signed intake entity envelope and returns the fold revision. */
export function validateIntakeRequestEvent(event: NostrEvent): IntakeRevision {
  if (event.kind !== KIND_COLLABORATION_ENTITY) fail('intake request must be kind 30910');
  if (firstTagValue(event, 't') !== 'manifest:intake') fail('intake request topic must be manifest:intake');
  const scope = firstTagValue(event, 'a'); const d = firstTagValue(event, 'd');
  if (!scope || !d) fail('intake request requires repository and d tags');
  const outer = parseStrictJson(event.content) as Record<string, unknown>;
  if (outer['schema'] !== 'manifest.collaboration-entity.v1' || outer['type'] !== 'intake' || outer['scope'] !== scope) fail('invalid intake collaboration envelope');
  const request = outer['data'] as IntakeRequest;
  if (request?.schema !== 'manifest.intake-request.v1' || request.repository !== scope || typeof request.title !== 'string' || request.title.trim().length === 0) fail('invalid intake request payload');
  const parsed = parseDValue(d);
  if (parsed.namespace !== 'intake' || parsed.scope !== scope || parsed.id !== request.intake_id || !/^[0-9a-f]{64}$/.test(request.intake_id)) fail('intake d tag does not match its request');
  if (request.requester?.type !== 'principal' || request.requester.pubkey !== event.pubkey) fail('intake requester must be the exact event author');
  assertPolicyCoordinate(request.policy, scope);
  if (!/^[0-9a-f]{64}$/.test(request.policy_event_id)) fail('intake policy revision must be a lowercase event ID');
  const coordinate = `30910:${event.pubkey}:${d}`;
  return { event_id: event.id, author: event.pubkey, created_at: event.created_at, coordinate, request, evidence: { Author: event.pubkey, EventID: event.id, NonceTargets: null } };
}
