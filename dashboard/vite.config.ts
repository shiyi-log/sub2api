import tailwindcss from '@tailwindcss/vite';
import vue from '@vitejs/plugin-vue';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';

export default defineConfig({
  resolve: { alias: { '@vben/tailwind-config/theme': fileURLToPath(new URL('./vendor/theme.css', import.meta.url)) } },
  plugins: [vue(), tailwindcss()],
  server: {
    proxy: {
      '/api': process.env.MANAGER_DEV_TARGET ?? 'http://127.0.0.1:8098',
    },
  },
});
