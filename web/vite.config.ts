import { fileURLToPath } from 'node:url'
import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vite'
import { fixtures } from './vite-plugins/fixtures.ts'

const repoRoot = fileURLToPath(new URL('..', import.meta.url))

export default defineConfig({
  // The fixtures plugin applies itself only to `vite --mode fixtures`.
  plugins: [vue(), fixtures()],
  server: {
    // Lets the dev server and Vitest read ../contracts/fixtures.
    fs: { allow: [repoRoot] },
  },
})
