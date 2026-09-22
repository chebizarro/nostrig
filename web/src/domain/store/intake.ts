import { foldIntakeHistory } from '../entities/intake-fold';
import { visibleIntakeRows, type IntakeDecision, type IntakeFoldInput, type IntakePolicy, type IntakeQueueItem, type TriageQueueModel } from '../entities/intake-types';
import { coordinateParts, KIND_COLLABORATION_ENTITY, KIND_OPERATION } from '../protocol/coordinates';
import { validateIntakeRequestEvent } from '../protocol/intake-events';
import { validateTriageDecisionEvent } from '../protocol/triage-events';
import {
  conversationEventsFromRaw, intakeConversationReferences, intakeSlaBadge,
  repositoryConversationOrigins, repositorySlaPolicy, validCustomers,
} from './customers';
import type { FreshnessEvidence } from './evidence';
import type { EntityProjection, ManifestDatabase, StoredEvent } from './schema';
import type { NostrEvent } from '../wire/nostr-event';

function event(row: StoredEvent): NostrEvent { return { id: row.id, pubkey: row.pubkey, created_at: row.created_at, kind: row.kind, tags: row.tags, content: row.content, sig: row.sig }; }
function owner(repository: string): string { return coordinateParts(repository).author; }
function data(entity: EntityProjection | undefined): Record<string, unknown> | null {
  if (!entity) return null;
  try { const value = JSON.parse(entity.data) as unknown; return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : null; } catch { return null; }
}

export interface TriageQueueCorpus { queue: TriageQueueModel; decisions: IntakeDecision[]; entities: EntityProjection[] }

export async function assembleTriageQueue(db: ManifestDatabase, repository: string, viewer: string | null, evidence: FreshnessEvidence): Promise<TriageQueueModel> {
  return (await assembleTriageCorpus(db, repository, viewer, evidence)).queue;
}

export async function assembleTriageCorpus(db: ManifestDatabase, repository: string, viewer: string | null, evidence: FreshnessEvidence): Promise<TriageQueueCorpus> {
  const transaction = db.transaction(['raw_events', 'projection_entities'], 'readonly');
  const [raw, entities] = await Promise.all([transaction.objectStore('raw_events').getAll(), transaction.objectStore('projection_entities').getAll()]);
  await transaction.done;
  const revisions = raw.flatMap((row) => { try { return row.kind === KIND_COLLABORATION_ENTITY ? [validateIntakeRequestEvent(event(row))] : []; } catch { return []; } }).filter((revision) => revision.request.repository === repository);
  const decisions = raw.flatMap((row) => { try { return row.kind === KIND_OPERATION ? [validateTriageDecisionEvent(event(row))] : []; } catch { return []; } });
  const policyEntity = entities.find((entity) => entity.type === 'policy' && entity.scope === repository && entity.entityId === 'current');
  const policyData = data(policyEntity);
  const policy: IntakePolicy = policyData === null ? { Repository: '', Policy: '', PolicyEventID: '', Settings: { writers: null } } : { Repository: repository, Policy: policyEntity!.coordinate, PolicyEventID: policyEntity!.sourceEventId, Settings: policyData as IntakePolicy['Settings'] };
  const configurationEntity = entities.find((entity) => entity.type === 'intake-configuration' && entity.scope === repository && entity.entityId === 'current');
  const configuration = data(configurationEntity) ?? {};
  const known_revisions = Object.fromEntries(revisions.map((revision) => [revision.event_id, { coordinate: revision.coordinate, created_at: revision.created_at, request: revision.request }]));
  const known_decision_intake = Object.fromEntries(decisions.map((decision) => [decision.event_id, decision.payload.intake]));
  const rows: IntakeQueueItem[] = [...new Set(revisions.map((revision) => revision.coordinate))].sort().map((coordinate) => {
    const requestRevisions = revisions.filter((revision) => revision.coordinate === coordinate);
    const input: IntakeFoldInput = { coordinate, revisions: requestRevisions, decisions: decisions.filter((decision) => decision.payload.intake === coordinate), policy, policy_resolved: policyData !== null, configuration, ...(configurationEntity ? { configuration_event_id: configurationEntity.sourceEventId } : {}), configuration_resolved: configurationEntity !== undefined, known_revisions, known_decision_intake, evaluation_instant: evidence.highWaterCreatedAt ?? 0 };
    const fold = foldIntakeHistory(input); const current = requestRevisions.find((revision) => revision.event_id === fold.fold.current_event_id)!;
    return { coordinate, title: current.request.title, submitter: fold.fold.submitter!, currentRevision: fold.fold.current_event_id!, fold };
  });
  const triagers = entities.filter((entity) => entity.type === 'role-grant-snapshot').flatMap((entity) => {
    const grant = data(entity);
    const methods = Array.isArray(grant?.['method_scopes']) ? grant['method_scopes'] : [];
    const scopes = Array.isArray(grant?.['repository_scopes']) ? grant['repository_scopes'] : [];
    return grant?.['state'] === 'active' && typeof grant['principal'] === 'string' && scopes.includes(repository) && methods.some((method) => typeof method === 'string' && method.startsWith('triage/')) ? [grant['principal']] : [];
  });
  const canTriage = viewer !== null && (viewer === owner(repository) || triagers.includes(viewer));
  // Customer, tier, and SLA clock readings plus conversation anchors are
  // qualified display enrichments from the same projections, computed at the
  // render cut the evidence names. The browser never derives breach alerts.
  const customers = validCustomers(entities, repository);
  const slaPolicy = repositorySlaPolicy(entities, repository);
  const origins = repositoryConversationOrigins(entities, repository);
  const conversationEvents = conversationEventsFromRaw(raw);
  const cut = evidence.highWaterCreatedAt ?? 0;
  const enriched = rows.map((row) => {
    const badge = intakeSlaBadge(row, decisions, customers, slaPolicy?.tiers ?? null, cut);
    const references = intakeConversationReferences(conversationEvents, row.coordinate, origins, true);
    return {
      ...row,
      ...(badge === null ? {} : { sla: badge }),
      ...(references.length === 0 ? {} : { conversation: references.map((reference) => ({ reference_id: reference.reference_id, reference: { ...reference.reference } })) }),
    };
  });
  const visible = visibleIntakeRows(enriched, viewer, owner(repository), triagers).map((row) => ({ ...row, canWithdraw: viewer === row.submitter }));
  const reasons = [...(evidence.coverage === 'complete' ? [] : evidence.reasons.map(String)), ...(policyData === null ? ['missing-policy'] : [])];
  const queue: TriageQueueModel = { rows: visible, count: visible.length, complete: reasons.length === 0 && visible.every((row) => row.fold.fold.completeness.admission_resolved && row.fold.fold.completeness.decisions_settled), incompleteReasons: [...new Set(reasons)].sort(), canTriage };
  return { queue, decisions, entities };
}
