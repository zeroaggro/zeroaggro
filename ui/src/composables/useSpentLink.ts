import { onBeforeUnmount } from 'vue';
import { useRouter } from 'vue-router';
import { enterAfterSpentLink, type Welcome } from '../state/session';
import { useSession } from './useApi';

/**
 * The way off a screen whose mailed link was just spent (passkey sign-up and recovery, a password
 * reset, an invite sign-up). While the screen is shown it enters the dashboard
 * (enterAfterSpentLink: a failed check boots again, never back to the form) and goes to `/`.
 * Once the user left it (another page, or a newer link remounted it) an answer that arrives late
 * still settles the session, but quietly: signed in, the session opens; a failed check changes
 * nothing, and nothing navigates, so the page the user went to keeps its route and its draft.
 */
export function useSpentLink() {
  const session = useSession();
  const router = useRouter();
  let gone = false;
  onBeforeUnmount(() => {
    gone = true;
  });

  /** Goes to `/` (sign-in or the dashboard), unless the screen was left. */
  function home() {
    if (!gone) void router.push('/');
  }

  /**
   * The server signed this browser in. `home`: `always` for a screen that also shows signed in
   * (reset password), so it must be left by hand; `unlessSignedIn` where Root leaves it once the
   * session is ready.
   */
  async function enter(welcome: Welcome, then: 'always' | 'unlessSignedIn' = 'unlessSignedIn') {
    if (!session) return home();
    if (gone) {
      await session.completeSignIn(welcome).catch(() => undefined);
      return;
    }
    await enterAfterSpentLink(session, welcome);
    // The answer came while the screen was shown, so this flow owns the way on, even though a
    // failed check just swapped the screen for the boot screen (Root): never back to the form.
    if (then === 'always' || session.state.phase !== 'ready') void router.push('/');
  }

  return { enter, home };
}
