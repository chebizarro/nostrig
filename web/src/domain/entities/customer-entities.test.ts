import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { validateCollaborationEntityEvent } from '../protocol/validate';
import {
  matchRoutingRule, slaPolicyTierTarget,
  validateConversationOriginsData, validateCustomerData, validateRoutingRulesData, validateSLAPolicyData,
} from './customer-entities';
import type { NostrEvent } from '../wire/nostr-event';

interface Vector {
  name: string; about: string; event: NostrEvent; accepted: boolean;
  type?: string; canonical?: string; error?: string;
}
interface RuleRow { rule: string; evaluator_revision: string; subject_type: string; source_types: string[] }
interface Corpus { schema: string; vectors: Vector[]; customer_sla_rules: RuleRow[] }

const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/protocol/testdata/web/v1/customer-entities.json');
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus;

function typedCanonical(type: string, data: string, scope: string, id: string, pubkey: string): string {
  switch (type) {
    case 'customer':
      return validateCustomerData(data, scope, id).canonical;
    case 'conversation-origins':
      return validateConversationOriginsData(data, scope).canonical;
    case 'sla-policy':
      return validateSLAPolicyData(data, scope).canonical;
    case 'routing-rules':
      return validateRoutingRulesData(data, scope).canonical;
    default:
      throw new Error(`unexpected type ${type} for ${pubkey}`);
  }
}

describe('certified customer-request entity validation', () => {
  it('loads the Go fixture in place', () => expect(corpus.schema).toBe('manifest.web-customer-entities.v1'));
  for (const vector of corpus.vectors) {
    if (vector.accepted) {
      it(`accepts ${vector.name} with Go-identical canonical bytes`, () => {
        const entity = validateCollaborationEntityEvent(vector.event);
        expect(entity.type).toBe(vector.type);
        expect(typedCanonical(entity.type, entity.data, entity.scope, entity.id, vector.event.pubkey)).toBe(vector.canonical);
      });
    } else {
      it(`refuses ${vector.name} with Go-identical error`, () => {
        expect(() => validateCollaborationEntityEvent(vector.event)).toThrowError(vector.error);
      });
    }
  }
});

describe('customer sla rule vocabulary', () => {
  // The browser displays breach notifications; it never derives them. This
  // table certifies the display vocabulary only — timer derivation is the
  // worker's, as documented in docs/designs/customer-requests-rollout.md.
  it('matches the Go-owned V3 vocabulary', () => {
    expect(corpus.customer_sla_rules).toEqual([
      { rule: 'customer-sla-response-breached', evaluator_revision: 'manifest.notification-rules.v3', subject_type: 'intake', source_types: ['customer-sla-timer'] },
      { rule: 'customer-sla-resolution-breached', evaluator_revision: 'manifest.notification-rules.v3', subject_type: 'intake', source_types: ['customer-sla-timer'] },
      { rule: 'customer-sla-response-approaching', evaluator_revision: 'manifest.notification-rules.v3', subject_type: 'intake', source_types: ['customer-sla-timer'] },
      { rule: 'customer-sla-resolution-approaching', evaluator_revision: 'manifest.notification-rules.v3', subject_type: 'intake', source_types: ['customer-sla-timer'] },
    ]);
  });
});

describe('typed helpers', () => {
  const routing = corpus.vectors.find((vector) => vector.name === 'routing-rules')!;
  const sla = corpus.vectors.find((vector) => vector.name === 'sla-policy')!;
  it('first enabled match wins and disabled rules never consume a match', () => {
    const entity = validateCollaborationEntityEvent(routing.event);
    const rules = validateRoutingRulesData(entity.data, entity.scope).value;
    expect(matchRoutingRule(rules, { customer: 'acme', tier: 'strategic', source: 'self-service' })?.id).toBe('strategic-platform');
    expect(matchRoutingRule(rules, { customer: 'acme', tier: 'standard', source: 'self-service' })?.id).toBe('catch-all');
  });
  it('resolves tier targets and refuses absent tiers', () => {
    const entity = validateCollaborationEntityEvent(sla.event);
    const policy = validateSLAPolicyData(entity.data, entity.scope).value;
    expect(slaPolicyTierTarget(policy, 'strategic')?.response_seconds).toBe(600);
    expect(slaPolicyTierTarget(policy, 'absent')).toBeNull();
  });
});

describe('customer entity validation purity', () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'customer-entities.ts'), 'utf8');
  it('imports no relay, storage, network, clock, database, filesystem, or entropy implementation', () => {
    expect(source).not.toMatch(/from\s+['"][^'"]*\/(?:relay|store|materializer)\//);
    expect(source).not.toMatch(/\b(?:Date\.now|new\s+Date|Math\.random|fetch|WebSocket|indexedDB|crypto\.getRandomValues)\b/);
  });
});
