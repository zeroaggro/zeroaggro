import { computed } from 'vue';
import { ApiError } from '../api/errors';
import type { ConnectionMode, ConnectionStatus } from '../api/types';
import { useConnectionStatus, useProjects } from '../queries';
import { invalidateQueries } from '../queries/cache';
import { connectionDisplay, localConnectionStatus, nextDemoMode } from '../domain/connection';
import { safeHttpUrl } from '../domain/format';
import { useApiContext } from './useApi';

/**
 * Cloud ↔ Local Relay awareness.
 * - Fixture mode: the status comes from the fixture and the actions drive the demo connection.
 * - http mode: there is no connection endpoint; the state is derived from the server kind
 *   (GET /api/v1/server) and the projects query (localConnectionStatus). "Back to Cloud" is a
 *   top-level navigation to the configured Cloud URL (VITE_CLOUD_URL); "Retry" refetches.
 */
export function useConnection() {
  const ctx = useApiContext();
  const query = useConnectionStatus();
  const projects = useProjects();

  const status = computed<ConnectionStatus | null>(() => {
    if (ctx.capabilities.connectionEndpoint) return query.value.data ?? null;
    // A failed refresh counts too: the last good projects stay on screen, but Cloud is unreachable.
    const err = projects.value.error ?? projects.value.refreshError;
    const kind = ctx.session?.state.server?.kind ?? null;
    return localConnectionStatus(kind, window.location.origin, err instanceof ApiError && err.isNetwork);
  });
  const failed = computed(() => ctx.capabilities.connectionEndpoint && !!(query.value.error ?? query.value.refreshError));
  const display = computed(() => connectionDisplay(status.value, failed.value));
  const isDemo = computed(() => !!ctx.demo);

  function setDemo(mode: ConnectionMode): boolean {
    if (!ctx.demo) return false;
    ctx.demo.setConnectionMode(mode);
    invalidateQueries();
    return true;
  }

  return {
    status,
    display,
    isDemo,
    /** Demo-only: the mockup's click-to-cycle pill. */
    cycleDemo(): void {
      setDemo(nextDemoMode(display.value.mode));
    },
    switchToRelay(): void {
      if (setDemo('relay')) return;
      const url = safeHttpUrl(status.value?.relay_url);
      if (url) window.location.assign(url);
    },
    retryCloud(): void {
      if (setDemo('cloud')) return;
      invalidateQueries();
    },
    backToCloud(): void {
      if (setDemo('cloud')) return;
      window.location.assign(ctx.cloudUrl);
    },
  };
}
