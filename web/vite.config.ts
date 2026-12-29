import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vite'

export default defineConfig({
  plugins: [vue()],
  build: { assetsInlineLimit: 0, chunkSizeWarningLimit: 600 }, // the CSP allows no inline scripts
  server: { proxy: { '/api': 'http://127.0.0.1:8080' } },
})
