import { describe, expect, it } from 'vitest'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonObject, JsonValue } from '../wire/types'
import { loadCorpus } from '../../test/corpus'
import {
  encodeIssueDocument,
  materialRevision,
  normalizeIssueDocument,
  normalizeTime,
  type IssueDocument,
} from './model'

function field(value: JsonValue | undefined, key: string): JsonValue | undefined {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) {
    return undefined
  }
  return (value as JsonObject)[key]
}

function reify(value: JsonValue | undefined): Record<string, unknown> {
  return JSON.parse(encodeGoJson(value)) as Record<string, unknown>
}

function minimal(overrides: Partial<IssueDocument> = {}): IssueDocument {
  return { id: 'task-1', title: 'task', status: 'open', ...overrides }
}

describe('taskmodel Normalize and MaterialRevision parity', () => {
  it('matches the Go v2-compatibility corpus revision and exact material bytes', () => {
    const file = loadCorpus('materializer').find((candidate) => candidate.name === 'v2-compatibility.json')
    if (file === undefined) {
      throw new Error('missing v2-compatibility corpus vector')
    }
    const observation = field(file.value, 'observation')
    const state = reify(field(observation, 'state'))
    expect(state['created_at']).toBe(1_700_000_000)
    expect(state['updated_at']).toBe(1_700_003_600)
    const dependencies = (state['dependencies'] as Record<string, unknown>[])
      .filter((dependency) => dependency['type'] === 'blocks' && !String(dependency['target']).startsWith('external:'))
      .map((dependency) => ({
        issue_id: String(state['id']),
        depends_on_id: String(dependency['target']),
        type: String(dependency['type']),
        created_at: '1970-01-01T00:00:37Z',
        created_by: String(dependency['created_by']),
      }))
    const document: IssueDocument = {
      id: String(state['id']),
      title: String(state['title']),
      description: String(state['description']),
      status: String(state['status']),
      priority: `P${String(state['priority'])}`,
      issue_type: String(state['issue_type']),
      assignee: String(state['assignee']),
      created_at: '2023-11-14T22:13:20Z',
      updated_at: '2023-11-14T23:13:20Z',
      started_at: '1970-01-01T00:00:20Z',
      labels: [...(state['labels'] as string[])],
      dependencies,
      dependency_count: dependencies.length,
      repository: String(state['repository']),
    }
    const normalized = normalizeIssueDocument(document)
    expect(encodeIssueDocument(normalized)).toBe(
      '{"id":"task-1","title":"compatibility","description":"projected into the V2 wire model","status":"in_progress","issue_type":"bug","assignee":"alice","created_at":"2023-11-14T22:13:20Z","updated_at":"2023-11-14T23:13:20Z","started_at":"1970-01-01T00:00:20Z","labels":["regression"],"depends_on":["task-9"],"dependencies":[{"issue_id":"task-1","depends_on_id":"task-9","type":"blocks","created_at":"1970-01-01T00:00:37Z","created_by":"e39843da385ccb900177523403ccb56b60e39bcec65455fe45727c83e1495245"}],"dependency_count":1,"repository":"30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo","metadata":{"nip34.repo_addr":"30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo"},"priority":1}',
    )
    expect(materialRevision(document)).toBe(field(observation, 'v2_compatibility_revision'))
    expect(field(observation, 'v2_compatibility_revision')).toBe(
      '80ccd6dc26f4b001db95dd7d776795de380e40bd5ef8facf999bfff3cfa2212a',
    )
  })

  it('normalizes without mutating, derives legacy dependencies, and is idempotent', () => {
    const input = minimal({
      id: ' task-1 ',
      title: ' task ',
      status: ' OPEN ',
      priority: ' p2 ',
      depends_on: [' task-2 '],
    })
    const before = JSON.stringify(input)
    const once = normalizeIssueDocument(input)
    const twice = normalizeIssueDocument(once)
    expect(JSON.stringify(input)).toBe(before)
    expect(once).toEqual(twice)
    expect(once.depends_on).toEqual(['task-2'])
    expect(once.dependencies).toEqual([{ issue_id: 'task-1', depends_on_id: 'task-2', type: 'blocks' }])
    expect(() => normalizeIssueDocument(minimal({
      depends_on: ['task-3'],
      dependencies: [{ issue_id: 'task-1', depends_on_id: 'task-2', type: 'blocks' }],
    }))).toThrow(/depends_on disagrees/)
  })

  it('normalizes RFC3339Nano offsets and trailing fractional zeroes deterministically', () => {
    expect(normalizeTime(' 2024-01-02T03:04:05.120000000+02:30 ')).toBe('2024-01-02T00:34:05.12Z')
    expect(normalizeTime('2024-02-29T23:59:59Z')).toBe('2024-02-29T23:59:59Z')
    expect(() => normalizeTime('2023-02-29T00:00:00Z')).toThrow(/invalid RFC3339/)
  })

  it('sorts Go UTF-8 map keys, filters runtime metadata, and emits numeric priority last', () => {
    const left = minimal({
      priority: 'P1',
      metadata: { '\u{10000}': 'supplementary', '\uE000': 'bmp', 'nostr.cursor': 'one' },
    })
    const right = minimal({
      priority: 'P1',
      metadata: { 'nostr.cursor': 'two', '\uE000': 'bmp', '\u{10000}': 'supplementary' },
    })
    const encoded = encodeIssueDocument(normalizeIssueDocument(left))
    expect(encoded.indexOf('\uE000')).toBeLessThan(encoded.indexOf('\u{10000}'))
    expect(encoded.endsWith(',"priority":1}')).toBe(true)
    expect(materialRevision(left)).toBe(materialRevision(right))
  })

  it('validates and canonically sorts material artifacts', () => {
    const a = 'a'.repeat(64)
    const b = 'b'.repeat(64)
    const normalized = normalizeIssueDocument(minimal({
      evidence: [
        { url: `https://blossom.test/${b}`, sha256: b },
        { url: `https://blossom.test/${a}`, sha256: a },
      ],
    }))
    expect(normalized.evidence?.map((artifact) => artifact.sha256)).toEqual([a, b])
    const expiring = normalizeIssueDocument(minimal({
      evidence: [{ url: `https://blossom.test/${a}`, sha256: a, expires_at: 1_800_000_000 }],
    }))
    expect(encodeIssueDocument(expiring)).toContain(`"sha256":"${a}","expires_at":1800000000`)
    expect(() => normalizeIssueDocument(minimal({
      evidence: [{ url: `https://blossom.test/${a}`, sha256: a, expires_at: 0 }],
    }))).toThrow(/expires_at/)
    expect(() => normalizeIssueDocument(minimal({
      patches: [{ url: '', sha256: '', reference: 'nostr:artifact' }],
    }))).toThrow(/large artifacts/)
    expect(materialRevision(minimal({ priority: 'P7' }))).toBe('')
  })
})
