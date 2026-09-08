import { describe, expect, it } from 'vitest'
import { stripBlossomExtension } from './blossom'

function sha(): string {
  return 'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789'
}

describe('stripBlossomExtension', () => {
  it('returns no-extension URL unchanged', () => {
    const raw = `https://blossom.example/${sha()}`
    expect(stripBlossomExtension(raw)).toBe(raw)
  })

  it('strips a single extension', () => {
    const raw = `https://blossom.example/${sha()}.png`
    const expected = `https://blossom.example/${sha()}`
    expect(stripBlossomExtension(raw)).toBe(expected)
  })

  it('strips multi-dot extensions (e.g. .tar.gz)', () => {
    const raw = `https://blossom.example/${sha()}.tar.gz`
    const expected = `https://blossom.example/${sha()}`
    expect(stripBlossomExtension(raw)).toBe(expected)
  })

  it('preserves path prefix', () => {
    const raw = `https://blossom.example/prefix/${sha()}.pdf`
    const expected = `https://blossom.example/prefix/${sha()}`
    expect(stripBlossomExtension(raw)).toBe(expected)
  })

  it('returns unparseable URL unchanged', () => {
    const raw = '://invalid'
    expect(stripBlossomExtension(raw)).toBe(raw)
  })

  it('returns non-sha256 URL unchanged', () => {
    const raw = 'https://blossom.example/README.txt'
    expect(stripBlossomExtension(raw)).toBe(raw)
  })

  it('returns extension-only URL unchanged (no sha256 in path)', () => {
    const raw = 'https://blossom.example/image.png'
    expect(stripBlossomExtension(raw)).toBe(raw)
  })

  it('is idempotent', () => {
    for (const ext of ['', '.png', '.pdf', '.tar.gz']) {
      const raw = `https://blossom.example/${sha()}${ext}`
      const once = stripBlossomExtension(raw)
      const twice = stripBlossomExtension(once)
      expect(twice).toBe(once)
    }
  })

  it('does not strip dots in the hostname', () => {
    const raw = `https://blossom.example.com/${sha()}.png`
    const expected = `https://blossom.example.com/${sha()}`
    expect(stripBlossomExtension(raw)).toBe(expected)
  })
})