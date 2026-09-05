import { readFileSync, readdirSync, statSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const sourceRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..')
function files(path: string): string[] {
  return readdirSync(path).flatMap((name) => {
    const entry = join(path, name)
    return statSync(entry).isDirectory() ? files(entry) : [entry]
  })
}

describe('complete product presentation boundaries', () => {
  const preact = files(sourceRoot).filter((path) => path.endsWith('.tsx') && !path.endsWith('.test.tsx'))
  it('finds every production Preact module', () => expect(preact.length).toBeGreaterThan(20))
  it.each(preact)('%s cannot import relay, IndexedDB, protocol-fold, or signer implementations', (path) => {
    const source = readFileSync(path, 'utf8')
    expect(/from\s+['"][^'"]*\/domain\/(?:relay|store|materializer|protocol|auth\/signer)(?:\/|['"])/.exec(source), path).toBeNull()
    expect(/\b(?:indexedDB|IDBDatabase|WebSocket|new\s+Worker|window\.nostr)\b/.exec(source), path).toBeNull()
  })
  it('relay health presentation consumes only a presentation-safe view model', () => {
    const source = readFileSync(join(sourceRoot, 'ui/SettingsView.tsx'), 'utf8')
    expect(source).toMatch(/RelayHealthView/)
    expect(source).toMatch(/from ['"]\.\.\/app\/view-models['"]/)
    expect(source).not.toMatch(/domain\/relay/)
  })
  it('pending intent overlays stay out of Worker facts, stores, folds, counts, visibility, saved views, notifications, and CAS', () => {
    const roots = ['worker', 'domain/store', 'domain/materializer', 'domain/savedview', 'domain/notification', 'domain/entities']
    const semantic = roots.flatMap((root) => files(join(sourceRoot, root)))
      .filter((path) => /\.(?:ts|tsx)$/.test(path) && !/\.test\.tsx?$/.test(path))
    for (const path of semantic) {
      expect(readFileSync(path, 'utf8'), path).not.toMatch(/(?:app\/pending-intents|PendingIntentOverlay|derivePendingIntentOverlays)/)
    }
  })
  it('task presence consumes only the Worker-qualified snapshot', () => {
    const source = readFileSync(join(sourceRoot, 'ui/task/task-presence.tsx'), 'utf8')
    expect(source).toMatch(/from ['"]\.\.\/\.\.\/worker\/messages['"]/)
    expect(source).not.toMatch(/domain\/(?:relay|protocol|store|materializer)/)
  })
})
