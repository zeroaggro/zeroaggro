import { inject, type App, type InjectionKey } from 'vue';
import type { ApiContext, ZeroAggroClient } from '../api';
import type { Session } from '../state/session';

export const API_KEY: InjectionKey<ApiContext> = Symbol('zeroaggro-api');

export function provideApi(app: App, ctx: ApiContext): void {
  app.provide(API_KEY, ctx);
}

export function useApiContext(): ApiContext {
  const ctx = inject(API_KEY, null);
  if (!ctx) throw new Error('ZeroAggro API context not provided (call provideApi in main.ts or the test mount)');
  return ctx;
}

/** The only way components reach the API. */
export function useApi(): ZeroAggroClient {
  return useApiContext().client;
}

/** The cookie session of http mode; null in fixture mode (no login). */
export function useSession(): Session | null {
  return useApiContext().session;
}
