import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { foldIntakeHistory } from './intake-fold';
import type { IntakeFoldInput, IntakeFoldResult } from './intake-types';

interface Corpus { schema: string; vectors: { name: string; input: IntakeFoldInput; result: IntakeFoldResult }[] }
const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/intake/testdata/web/v1/intake-fold.json');
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus;

describe('certified intake fold', () => {
  it('loads the Go fixture in place', () => expect(corpus.schema).toBe('manifest.web-intake-fold.v1'));
  for (const vector of corpus.vectors) {
    it(`matches Go bytes for ${vector.name}`, () => expect(JSON.stringify(foldIntakeHistory(vector.input))).toBe(JSON.stringify(vector.result)));
    it(`is arrival permutation stable for ${vector.name}`, () => expect(foldIntakeHistory({ ...vector.input, revisions: [...(vector.input.revisions ?? [])].reverse(), decisions: [...(vector.input.decisions ?? [])].reverse() })).toEqual(vector.result));
  }
  it('distinguishes pending missing evidence from rejected pins', () => {
    const base = corpus.vectors[0]!.input;
    const decision = { event_id: '9'.repeat(64), author: 'a'.repeat(64), created_at: 1700000100, op: 'triage/decline' as const, payload: { schema: 'manifest.intake-decision.v1', intake: base.coordinate, intake_event_id: '8'.repeat(64), reason: 'out-of-scope', previous_frontier_digest: 'e'.repeat(64) } };
    expect(foldIntakeHistory({ ...base, decisions: [decision] }).dispositions[decision.event_id]).toBe('pending');
    expect(foldIntakeHistory({ ...base, decisions: [decision], known_revisions: { ...base.known_revisions, [decision.payload.intake_event_id]: { coordinate: 'foreign', created_at: 1, request: base.revisions![0]!.request } } }).dispositions[decision.event_id]).toBe('rejected');
  });
});
