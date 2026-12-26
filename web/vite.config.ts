import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const api = process.env.API_URL ?? 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [react()],
  // While developing, Vite serves the page and passes everything else on to cmd/api, so the browser
  // sees one origin, as it does in production.
  server: { proxy: { '/twirp': api, '/events': api } },
})
