import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { beforeAll, vi } from 'vitest';
import { createMemoryHistory, type Router } from 'vue-router';
import App from '../src/App.vue';
import Root from '../src/Root.vue';
import type { ApiContext } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import { API_KEY } from '../src/composables/useApi';
import { resetQueryCache } from '../src/queries/cache';
import { createAppRouter, routes } from '../src/router';
import { resetAppState } from '../src/state/appState';

/**
 * Loads every lazy view of the router. A cold Vite transform of a view chunk can take longer than a
 * test's 5 s on a busy CI runner, so it must not happen inside a test.
 */
export async function warmLazyViews(): Promise<void> {
  await Promise.all(
    routes.map((r) => (typeof r.component === 'function' ? (r.component as () => Promise<unknown>)() : undefined)),
  );
}

// Registered on import, so every test file that mounts the app through this module is covered.
beforeAll(warmLazyViews, 120_000);

export function resetSingletons(): void {
  resetAppState();
  resetQueryCache();
}

export interface Mounted {
  wrapper: VueWrapper;
  router: Router;
  ctx: ApiContext;
}

/** Mounts the full app on an in-memory router at `path` and waits for data to settle. */
export async function mountApp(path: string, ctx: ApiContext = createFixtureApi()): Promise<Mounted> {
  const router = createAppRouter(createMemoryHistory());
  await router.push(path);
  await router.isReady();
  const wrapper = mount(App, {
    attachTo: document.body,
    global: { plugins: [router], provide: { [API_KEY as symbol]: ctx } },
  });
  await settle();
  return { wrapper, router, ctx };
}

/**
 * Mounts the session gate (Root: boot → login | dashboard), as main.ts does, on an in-memory
 * router at `path`, and waits for the boot requests to settle.
 */
export async function mountRoot(path: string, ctx: ApiContext): Promise<Mounted> {
  const router = createAppRouter(createMemoryHistory());
  await router.push(path);
  await router.isReady();
  const wrapper = mount(Root, {
    attachTo: document.body,
    global: { plugins: [router], provide: { [API_KEY as symbol]: ctx } },
  });
  await settle();
  return { wrapper, router, ctx };
}

/** Flush promises + lazy route components until the DOM is stable (polling, no fixed sleeps). */
export async function settle(): Promise<void> {
  await flushPromises();
  await vi.dynamicImportSettled();
  await flushPromises();
}

export function issueTitles(wrapper: VueWrapper): string[] {
  return wrapper.findAll('[data-testid="issue"] .issue-title').map((n) => n.text());
}
