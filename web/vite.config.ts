import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

// 性能（v0.10.17）：把运行时与业务代码拆开。
// 业务代码几乎每次发版都变，框架代码很少变；拆开后老用户升级时只需重下业务包。
export default defineConfig({
  plugins: [react(), tailwindcss()],
  build: {
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes('node_modules')) return undefined
          if (id.includes('react-router')) return 'vendor-router'
          if (id.includes('@tanstack')) return 'vendor-query'
          if (id.includes('react-dom') || id.includes('/react/')) return 'vendor-react'
          // 其余依赖不强行归堆：让 Rollup 跟随各自的路由 chunk，避免把 markdown/动效库塞进首屏。
          return undefined
        },
      },
    },
  },
  server: {
    port: 45173,
    proxy: {
      '/api': 'http://localhost:48080',
      '/healthz': 'http://localhost:48080',
      '/readyz': 'http://localhost:48080',
    },
  },
})