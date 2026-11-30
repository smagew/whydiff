import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// The renderer as the Wails frontend: the same React app the Electron build used, bundled into
// frontend-dist/dist, which app/main.go embeds. `base: './'` keeps asset URLs relative, as the
// Wails asset server serves the bundle from its own origin.
export default defineConfig({
  root: 'src/renderer',
  base: './',
  plugins: [react()],
  build: { outDir: '../../frontend-dist/dist', emptyOutDir: true },
})
