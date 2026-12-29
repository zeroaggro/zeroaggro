import { computed, onBeforeUnmount, ref } from 'vue';
import { describeExportError, exportFallbackName, type ExportFailure } from '../domain/account';
import { useApiContext } from './useApi';
import { useCountdown } from './useCountdown';
import { useSessionCall } from './useSessionCall';

/**
 * How long the object URL of a saved file stays valid. Safari and some Firefox versions read the
 * blob after click() returns; revoking it at once can give an empty download.
 */
export const REVOKE_DELAY_MS = 40_000;

/** Hands a downloaded file to the browser: an object URL behind an `<a download>`, revoked later. */
export function saveBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  // Revoked by the timer even after the page unmounts: the browser may still be reading it.
  setTimeout(() => URL.revokeObjectURL(url), REVOKE_DELAY_MS);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.rel = 'noopener';
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  a.remove();
}

export type ExportPhase = 'idle' | 'busy' | 'done' | 'failed';

/**
 * "Download my data" (mockup D1): runs GET /api/v1/me/export and saves the file. A spent hourly
 * budget (429) disables the button until Retry-After has passed; a 401 drops to sign-in. Leaving
 * the page aborts a running export, so no download starts on another page.
 */
export function useAccountExport() {
  const ctx = useApiContext();
  const sessionCall = useSessionCall();
  const phase = ref<ExportPhase>('idle');
  const filename = ref('');
  const failure = ref<ExportFailure | null>(null);
  const { seconds: waitSec, start: startWait } = useCountdown(ctx.now);

  const rateLimited = computed(() => failure.value?.kind === 'rate_limited' && waitSec.value > 0);
  const disabled = computed(() => phase.value === 'busy' || rateLimited.value);
  let running: AbortController | null = null;
  onBeforeUnmount(() => running?.abort());

  async function run() {
    if (disabled.value) return;
    phase.value = 'busy';
    failure.value = null;
    startWait(null);
    const abort = (running = new AbortController());
    try {
      const file = await sessionCall(() => ctx.auth.exportAccount(abort.signal));
      if (abort.signal.aborted) return;
      const name = file.filename ?? exportFallbackName(ctx.now());
      saveBlob(file.blob, name);
      filename.value = name;
      phase.value = 'done';
    } catch (err) {
      if (abort.signal.aborted) return;
      const f = describeExportError(err, ctx.now());
      failure.value = f;
      startWait(f.retryAt);
      phase.value = 'failed';
    } finally {
      if (running === abort) running = null;
    }
  }

  return { phase, filename, failure, waitSec, rateLimited, disabled, run };
}
