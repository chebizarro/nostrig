import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { validateCollaborationEntityEvent } from '../protocol/validate'
import { validateDashboardData } from './dashboard-entities'
import type { NostrEvent } from '../wire/nostr-event'

interface Vector {
  name: string; about: string; event: NostrEvent; accepted: boolean;
  type?: string; canonical?: string; error?: string;
}
interface Corpus { schema: string; vectors: Vector[] }

const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/protocol/testdata/web/v1/dashboard-entities.json')
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus

describe('certified dashboard entity validation', () => {
  it('loads the Go fixture in place', () => expect(corpus.schema).toBe('manifest.web-dashboard-entities.v1'))
  for (const vector of corpus.vectors) {
    if (vector.accepted) {
      it(`accepts ${vector.name} with Go-identical canonical bytes`, () => {
        const entity = validateCollaborationEntityEvent(vector.event)
        expect(entity.type).toBe('dashboard')
        expect(validateDashboardData(entity.data, entity.scope, entity.id).canonical).toBe(vector.canonical)
      })
    } else {
      it(`refuses ${vector.name} with Go-identical error`, () => {
        expect(() => validateCollaborationEntityEvent(vector.event)).toThrowError(vector.error)
      })
    }
  }
})
