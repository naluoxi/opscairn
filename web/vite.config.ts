import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'
import { collectLicensePackages, webLicenses } from './build/licenses'
import { productBuildIsolation } from './build/product-isolation'

const licensePackages = new Set<string>()

// 开发服务器把后端 API 代理到控制端（默认 :8080）。
export default defineConfig({
  plugins: [vue(), collectLicensePackages(licensePackages), webLicenses(licensePackages), productBuildIsolation()],
  worker: { plugins: () => [collectLicensePackages(licensePackages), productBuildIsolation()] },
  resolve: {
    alias: [
      { find: '@', replacement: fileURLToPath(new URL('./src', import.meta.url)) },
      // esbuild miscompiles xterm 6's ESM requestMode when targeting ES2020 (evanw/esbuild#4508).
      { find: /^@xterm\/xterm$/, replacement: '@xterm/xterm/lib/xterm.js' },
    ],
  },
  server: {
    port: 5173,
    proxy: {
      // HTTP 与 WebSocket 均使用 /api；保留原 Host 以执行同源校验。
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
        ws: true,
      },
    },
  },
})
