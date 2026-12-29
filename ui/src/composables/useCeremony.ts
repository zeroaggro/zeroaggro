import { onBeforeUnmount, ref } from 'vue';
import { ApiError } from '../api';
import { describePasskeyError, type PasskeyAction, type PasskeyFailure } from '../domain/passkeys';
import { useApiContext } from './useApi';
import { useCountdown } from './useCountdown';

/**
 * One passkey step of a screen: `busy` while it runs (the browser prompt included), the failure
 * it ended with (domain/passkeys.ts), and the Retry-After countdown. Leaving the screen aborts a
 * running browser prompt and drops its outcome.
 *
 * `signedIn`: the step acts on the signed-in account. Its 401 alone does not prove the session
 * ended (a ceremony that is no longer live answers 401 too, ADR 0016), so /me decides: a 401
 * there drops to sign-in, as useSessionCall does; otherwise the step's failure shows. Anonymous
 * steps (sign-in, verify, recover) never touch the session on a 401: a dead link on the reset
 * page must not end another tab's session.
 */
export function useCeremony(options: { signedIn?: boolean } = {}) {
  const ctx = useApiContext();
  async function signedInStep(step: () => Promise<void>): Promise<void> {
    const generation = ctx.session?.generation();
    try {
      await step();
    } catch (err) {
      if (ctx.session && generation !== undefined && err instanceof ApiError && err.status === 401) {
        // Only a 401 of /me ends the session here; a failed probe (network) keeps it.
        const alive = await ctx.auth.me().catch(() => true);
        if (!alive) ctx.session.unauthorized(generation);
      }
      throw err;
    }
  }
  const busy = ref(false);
  const failure = ref<PasskeyFailure | null>(null);
  const wait = useCountdown(ctx.now);
  let running: AbortController | null = null;
  let gone = false;

  onBeforeUnmount(() => {
    gone = true;
    running?.abort();
  });

  /**
   * Runs `step` unless one runs or a wait is pending. True when it finished; false when it was
   * skipped, failed (see `failure`) or the screen was left meanwhile. `evenIfLeft`: also true when
   * it finished after the screen was left, for a step whose success the caller must still settle
   * (a spent link that signed the browser in, useSpentLink).
   */
  async function run(action: PasskeyAction, step: (signal: AbortSignal) => Promise<void>, opts: { evenIfLeft?: boolean } = {}): Promise<boolean> {
    if (busy.value || wait.seconds.value > 0) return false;
    const ctrl = new AbortController();
    running = ctrl;
    busy.value = true;
    failure.value = null;
    try {
      await (options.signedIn ? signedInStep(() => step(ctrl.signal)) : step(ctrl.signal));
      return !gone || opts.evenIfLeft === true;
    } catch (err) {
      if (gone || ctrl.signal.aborted) return false;
      failure.value = describePasskeyError(err, action, ctx.now());
      wait.start(failure.value.retryAt);
      return false;
    } finally {
      if (running === ctrl) running = null;
      busy.value = false;
    }
  }

  function clear() {
    failure.value = null;
  }

  return { busy, failure, wait, run, clear };
}
