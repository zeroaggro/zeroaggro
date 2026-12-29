import tailwindcss from '@tailwindcss/vite';
import vue from '@vitejs/plugin-vue';
import type { Plugin } from 'vite';
import { defineConfig } from 'vitest/config';
import { validateBuildEnv } from './src/config/env';

/**
 * Fails the build (and the dev server) on a bad VITE_API_MODE / VITE_CLOUD_URL instead of shipping
 * it. Validates `config.env`, the variables Vite itself loaded from its resolved root/envDir (shell
 * VITE_* variables win), so validation and the bundle always see the same values.
 */
function validateEnv(): Plugin {
  return {
    name: 'zeroaggro:validate-env',
    configResolved(config) {
      validateBuildEnv(config.env);
    },
  };
}

export default defineConfig({
  // Relative asset URLs: the same dist/ is embedded by zeroaggro-cloud and zeroaggro-relay.
  base: './',
  plugins: [validateEnv(), vue(), tailwindcss()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
  },
  test: {
    environment: 'happy-dom',
    include: ['tests/**/*.test.ts'],
    restoreMocks: true,
    // Vitest replaces CSS imports with empty strings; the contrast tests read tokens.css and base.css as text.
    css: { include: [/src\/styles\/(tokens|base)\.css/] },
  },
});
