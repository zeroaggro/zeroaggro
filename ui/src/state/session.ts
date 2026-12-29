/**
 * The browser session of http mode: which receiver serves the SPA, and whether the dashboard or
 * the login view shows. The credential itself is the HttpOnly session cookie
 * (`__Host-za_session` on the cloud, `za_session` on the relay), which JS never reads; nothing here is ever written to localStorage, sessionStorage or IndexedDB.
 *
 *   loading ──server info + /me──▶ ready | login | unreachable
 *   login ──login() / verifyEmail() / completeSignIn()──▶ ready
 *   ready ──401 on a read / logout() / showSignIn()──▶ login
 *   unreachable ──start()──▶ loading
 */
import { nextTick, reactive, readonly } from 'vue';
import type { AuthClient, Credentials, EmailVerification, ServerInfo } from '../api/auth';
import type { AuthSignal } from '../api/http';
import { resetQueryCache } from '../queries/cache';

/**
 * The login succeeded but /me still answers 401: the browser dropped the session cookie, e.g. a
 * Secure cookie on a plain-http page, or cookies blocked for this site.
 */
export class CookieNotKeptError extends Error {
  override readonly name = 'CookieNotKeptError';
  constructor() {
    super('The browser did not keep the session cookie');
  }
}

export type SessionPhase = 'loading' | 'unreachable' | 'login' | 'ready';

/**
 * Why the sign-in view shows, when it is not the first visit. The one notice mechanism of the
 * sign-in view (texts: domain/login.ts loginNoticeText): the session sets `expired` and
 * `signed_out` itself; other flows set theirs through Session.showSignIn.
 */
export type LoginNotice = 'expired' | 'signed_out' | ExternalSignInNotice | null;

/**
 * The notices a flow outside the session sets through Session.showSignIn: a password reset,
 * a deleted account, or this browser's own passkey revoked (its session ended with it).
 */
export type ExternalSignInNotice = 'password_reset' | 'account_deleted' | 'passkey_revoked';

/**
 * A one-time confirmation the dashboard shows after this sign-in (approved mockups A1 and A3
 * "done"): a confirmed address (password or passkey sign-up), an account created from an invite
 * link (#244, with a password or a passkey), a passkey sign-in, or a passkey recovery (with or
 * without revoking the older passkeys). Texts: domain/login.ts welcomeText.
 */
export type Welcome =
  | 'email_verified'
  | 'passkey_verified'
  | 'invite_joined'
  | 'invite_joined_passkey'
  | 'passkey_signed_in'
  | 'passkey_recovered'
  | 'passkey_recovered_revoked'
  | null;

export interface SessionState {
  phase: SessionPhase;
  /** Known once GET /api/v1/server answered; it picks the login form and the connection mode. */
  server: ServerInfo | null;
  /** The failure behind `unreachable`. */
  error: unknown;
  notice: LoginNotice;
  /** Set by the sign-in that just happened; cleared by dismissWelcome and the next sign-in. */
  welcome: Welcome;
  /** The last failed logout; the session is still valid then. */
  logoutError: unknown;
}

export interface Session extends AuthSignal {
  readonly state: Readonly<SessionState>;
  /** Boot (or retry): reads the server info, then /me. Concurrent calls share one run. */
  start(): Promise<void>;
  /**
   * Signs in, checks that the cookie stuck (/me), and shows the dashboard. Rejects with the
   * ApiError (401, 429, …) or CookieNotKeptError and stays on login.
   */
  login(credentials: Credentials): Promise<void>;
  /**
   * Confirms a cloud sign-up with the mailed token and signs in like login() (ADR 0005), with the
   * `email_verified` welcome. Rejects like login(): one ApiError 401 for every refusal.
   */
  verifyEmail(input: EmailVerification): Promise<void>;
  /**
   * A sign-in that ran outside the session (a passkey ceremony, api/passkeys.ts) just got its
   * session cookie from the server: checks that it stuck (/me) and shows the dashboard with
   * `welcome`, like login(). Rejects with CookieNotKeptError (or the /me failure) and stays put.
   */
  completeSignIn(welcome: Welcome): Promise<void>;
  /** Hides the welcome confirmation. */
  dismissWelcome(): void;
  /** Signs out on the server, then shows login. Rejects and stays signed in when it failed. */
  logout(): Promise<void>;
  /** Hides the failed-logout notice. */
  dismissLogoutError(): void;
  /**
   * Shows the sign-in view with `notice`, for a flow that ended the session on the server: a
   * password reset (`password_reset`, #81) or a deleted account (`account_deleted`, #54). From the
   * dashboard it drops to sign-in like an expiry; on the logged-out screens it only sets the
   * notice, and the caller navigates to `/` (the sign-in route). The next login clears it.
   */
  showSignIn(notice: ExternalSignInNotice): void;
  /**
   * The server just replaced this browser's session cookie while keeping it signed in (a
   * password change, #81, ends every session and sets a new one). Starts a new generation, so a
   * request still in flight with the old cookie cannot drop the dashboard with a 401.
   */
  credentialsRotated(): void;
}

/**
 * What the session needs of the AuthClient: boot, sign-in (login and email verification) and
 * sign-out only.
 */
export type SessionAuth = Pick<AuthClient, 'serverInfo' | 'me' | 'login' | 'verifyEmail' | 'logout'>;

export function createSession(client: SessionAuth): Session {
  const state = reactive<SessionState>({ phase: 'loading', server: null, error: null, notice: null, welcome: null, logoutError: null });
  // Bumped on every login and every drop to login: a read started under an older session can
  // neither end the current one nor loop the app between login and dashboard.
  let generation = 0;
  let starting: Promise<void> | null = null;

  function toLogin(notice: LoginNotice): void {
    generation++;
    state.phase = 'login';
    state.notice = notice;
    state.welcome = null;
    state.logoutError = null;
    // Drop the previous session's data once the dashboard has unmounted (its queries would
    // refetch on a reset while still mounted).
    void nextTick(resetQueryCache);
  }

  /** After the server accepted a sign-in: checks that the cookie stuck, then shows the dashboard. */
  async function enter(welcome: Welcome): Promise<void> {
    if (!(await client.me())) throw new CookieNotKeptError();
    generation++;
    resetQueryCache();
    state.notice = null;
    state.welcome = welcome;
    state.phase = 'ready';
  }

  async function run(): Promise<void> {
    state.phase = 'loading';
    state.error = null;
    try {
      state.server = await client.serverInfo();
      if (await client.me()) {
        generation++;
        // The cookie may belong to another account than the cached data (a recovery whose check
        // failed boots again here), so a booted session starts from an empty cache, as enter does.
        resetQueryCache();
        state.phase = 'ready';
      } else {
        state.phase = 'login';
      }
    } catch (err) {
      state.error = err;
      state.phase = 'unreachable';
    }
  }

  return {
    state: readonly(state) as Readonly<SessionState>,
    generation: () => generation,
    unauthorized(gen) {
      if (state.phase === 'ready' && gen === generation) toLogin('expired');
    },
    start() {
      starting ??= run().finally(() => {
        starting = null;
      });
      return starting;
    },
    async login(credentials) {
      await client.login(credentials);
      await enter(null);
    },
    async verifyEmail(input) {
      await client.verifyEmail(input);
      await enter('email_verified');
    },
    completeSignIn(welcome) {
      return enter(welcome);
    },
    dismissWelcome() {
      state.welcome = null;
    },
    async logout() {
      state.logoutError = null;
      try {
        await client.logout();
      } catch (err) {
        state.logoutError = err;
        throw err;
      }
      toLogin('signed_out');
    },
    dismissLogoutError() {
      state.logoutError = null;
    },
    showSignIn(notice) {
      if (state.phase === 'ready') toLogin(notice);
      else state.notice = notice;
    },
    credentialsRotated() {
      if (state.phase === 'ready') generation++;
    },
  };
}

/**
 * Enters the dashboard after a mailed link was spent and the server signed this browser in
 * (passkey sign-up and recovery, an invite-link sign-up). The link works once, so a failed check must never lead back to
 * its form: the session boots again instead and lands on the dashboard, on sign-in (the cookie
 * was dropped) or on the retry screen (offline).
 */
export async function enterAfterSpentLink(session: Session, welcome: Welcome): Promise<void> {
  try {
    await session.completeSignIn(welcome);
  } catch {
    await session.start();
  }
}
