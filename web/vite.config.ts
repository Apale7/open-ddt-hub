import { readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { gzipSync } from 'node:zlib'
import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'

function precompressDistPlugin(): Plugin {
  const exts = new Set(['.html', '.js', '.css', '.svg'])
  const walkAndCompress = (dir: string) => {
    for (const ent of readdirSync(dir)) {
      const full = join(dir, ent)
      const st = statSync(full)
      if (st.isDirectory()) {
        walkAndCompress(full)
        continue
      }
      const dot = ent.lastIndexOf('.')
      if (dot < 0 || !exts.has(ent.slice(dot).toLowerCase())) continue
      writeFileSync(full + '.gz', gzipSync(readFileSync(full), { level: 9 }))
      rmSync(full)
    }
  }
  return {
    name: 'ddt-hub-precompress-dist',
    apply: 'build',
    closeBundle() {
      walkAndCompress(resolve(__dirname, 'dist'))
    },
  }
}

export default defineConfig({
  plugins: [vue(), tailwindcss(), precompressDistPlugin()],
  base: './',
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    assetsInlineLimit: 8192,
  },
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': 'http://127.0.0.1:18765',
    },
  },
})
