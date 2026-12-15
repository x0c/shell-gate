import path from 'node:path'
import { defineConfig } from 'vite'

export default defineConfig({
  base: './',
  publicDir: false,
  build: {
    outDir: path.resolve(import.meta.dirname, '../internal/winpty/web'),
    emptyOutDir: false,
    target: 'es2022',
    cssCodeSplit: false,
    sourcemap: false,
    rolldownOptions: {
      input: path.resolve(import.meta.dirname, 'src/pty-terminal.ts'),
      output: {
        format: 'iife',
        entryFileNames: 'terminal.js',
        assetFileNames: (assetInfo) => {
          if (assetInfo.names?.some((n) => n.endsWith('.css'))) {
            return 'terminal.css'
          }
          return '[name][extname]'
        },
      },
    },
  },
})
