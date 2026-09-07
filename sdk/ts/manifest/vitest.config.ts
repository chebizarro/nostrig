import { defineConfig } from 'vitest/config'

export default defineConfig({
  test: {
    globals: true,
    // Node, always. This SDK exists for non-browser Node integrations; a jsdom
    // environment here would be testing a runtime the package does not target.
    environment: 'node',
    include: ['src/**/*.test.ts', 'examples/**/*.test.ts'],
  },
})
