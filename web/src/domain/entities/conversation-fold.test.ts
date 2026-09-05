import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { foldConversationHistory } from './conversation-fold';
import type { ConversationFoldInput, ConversationFoldResult } from './conversation-fold';

interface Corpus { schema: string; vectors: { name: string; input: ConversationFoldInput; result: ConversationFoldResult }[] }
const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/protocol/testdata/web/v1/conversation-fold.json');
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus;

describe('certified conversation fold', () => {
  it('loads the Go fixture in place', () => expect(corpus.schema).toBe('manifest.web-conversation-fold.v1'));
  for (const vector of corpus.vectors) {
    it(`matches Go bytes for ${vector.name}`, () => expect(JSON.stringify(foldConversationHistory(vector.input))).toBe(JSON.stringify(vector.result)));
    it(`is arrival permutation stable for ${vector.name}`, () => expect(foldConversationHistory({ ...vector.input, events: [...(vector.input.events ?? [])].reverse() })).toEqual(vector.result));
  }
});

describe('conversation fold purity', () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'conversation-fold.ts'), 'utf8');
  it('imports no relay, storage, network, clock, database, filesystem, or entropy implementation', () => {
    expect(source).not.toMatch(/from\s+['"][^'"]*\/(?:relay|store|materializer)\//);
    expect(source).not.toMatch(/\b(?:Date\.now|new\s+Date|Math\.random|fetch|WebSocket|indexedDB|crypto\.getRandomValues)\b/);
  });
  it('does not mutate its input', () => {
    const vector = corpus.vectors[0]!;
    const before = JSON.stringify(vector.input);
    foldConversationHistory(vector.input);
    expect(JSON.stringify(vector.input)).toBe(before);
  });
});
