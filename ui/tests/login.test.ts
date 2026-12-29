import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { ApiError, parseRetryAfter } from '../src/api/errors';
import { describeLoginError, loginNoticeText, secondsLeft } from '../src/domain/login';
import { invalidateQueries } from '../src/queries/cache';
import { createSession, type SessionAuth } from '../src/state/session';
import { adrError, adrProjects, json } from './adrFixtures';
import { callsTo, fill, mountHttp, noContent, receiver, submit, track, unauthorized, unmountAll } from './authHarness';
import { mountRoot, resetSingletons, settle } from './helpers';

const TOKEN = 'relay-admin-token-0123456789';
const PASSWORD = 'correct horse battery staple';

/** Everything any browser storage holds, as one string. */
function storageDump(): string {
  const dump = (s: Storage) => Array.from({ length: s.length }, (_, i) => `${s.key(i)}=${s.getItem(s.key(i)!)}`).join(';');
  return `${dump(localStorage)}|${dump(sessionStorage)}`;
}

describe('login view (ServerInfo.login)', () => {
  beforeEach(() => {
    resetSingletons();
    localStorage.clear();
    sessionStorage.clear();
  });
  afterEach(() => {
    unmountAll();
    vi.useRealTimers();
  });

  it('relay: a 401 /me shows the admin-token form; login posts {admin_token} as JSON and opens the dashboard', async () => {
    const server = receiver('relay');
    const setItem = vi.spyOn(Storage.prototype, 'setItem');
    const idbOpen = globalThis.indexedDB ? vi.spyOn(globalThis.indexedDB, 'open') : null;
    const { wrapper, router } = await mountHttp(server.fetch);

    expect(wrapper.find('[data-testid="login"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="login-token"]').attributes('type')).toBe('password');
    expect(wrapper.find('[data-testid="login-email"]').exists()).toBe(false);
    expect(wrapper.text()).toContain('Local Relay');
    // No read request is made before signing in.
    expect(callsTo(server.fetch, '/api/v1/projects')).toEqual([]);

    await fill(wrapper, { 'login-token': TOKEN });
    await submit(wrapper);

    const [login] = callsTo(server.fetch, '/api/v1/auth/login');
    expect(login!.init.method).toBe('POST');
    expect(login!.init.credentials).toBe('same-origin');
    expect(new Headers(login!.init.headers).get('Content-Type')).toBe('application/json');
    expect(JSON.parse(String(login!.init.body))).toEqual({ admin_token: TOKEN });

    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
    // The hash route survived the login.
    expect(router.currentRoute.value.fullPath).toBe('/home/dashboard');
    // Every read is cookie-only: same-origin credentials, no Authorization header.
    for (const c of callsTo(server.fetch, '/api/v1/projects')) {
      expect(c.init.credentials).toBe('same-origin');
      expect(new Headers(c.init.headers).has('Authorization')).toBe(false);
    }
    // The secret never reached any browser storage, nor the DOM after login.
    expect(setItem).not.toHaveBeenCalled();
    expect(storageDump()).not.toContain(TOKEN);
    if (idbOpen) expect(idbOpen).not.toHaveBeenCalled();
    expect(document.body.innerHTML).not.toContain(TOKEN);
  });

  it('cloud: shows email + password and posts {email, password} as JSON', async () => {
    const server = receiver('cloud');
    const setItem = vi.spyOn(Storage.prototype, 'setItem');
    const { wrapper } = await mountHttp(server.fetch);

    expect(wrapper.find('[data-testid="login-token"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="login-email"]').attributes('autocomplete')).toBe('username');
    expect(wrapper.find('[data-testid="login-password"]').attributes('type')).toBe('password');
    expect(wrapper.text()).toContain('ZeroAggro Cloud');

    await fill(wrapper, { 'login-email': ' a@example.com ', 'login-password': PASSWORD });
    await submit(wrapper);

    const [login] = callsTo(server.fetch, '/api/v1/auth/login');
    expect(new Headers(login!.init.headers).get('Content-Type')).toBe('application/json');
    expect(JSON.parse(String(login!.init.body))).toEqual({ email: 'a@example.com', password: PASSWORD });
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(setItem).not.toHaveBeenCalled();
    expect(storageDump()).not.toContain(PASSWORD);
  });

  it('a wrong credential shows one generic message and stays on the login view', async () => {
    const server = receiver('cloud', { '/api/v1/auth/login': () => json(adrError('unauthorized', 'no account for a@example.com'), 401) });
    const { wrapper } = await mountHttp(server.fetch);
    await fill(wrapper, { 'login-email': 'a@example.com', 'login-password': 'wrong' });
    await submit(wrapper);

    const error = wrapper.find('[data-testid="login-error"]');
    expect(error.text()).toBe('Email or password not accepted.');
    // The server's own message is never shown: it could reveal whether the email exists.
    expect(wrapper.text()).not.toContain('no account');
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(true);
    expect(wrapper.find<HTMLButtonElement>('[data-testid="login-submit"]').element.disabled).toBe(false);
  });

  it('429 shows the Retry-After wait and blocks submitting until it has passed', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = receiver('relay', {
      '/api/v1/auth/login': () =>
        new Response(JSON.stringify(adrError('rate_limited', 'too many attempts')), {
          status: 429,
          headers: { 'Content-Type': 'application/json', 'Retry-After': '30' },
        }),
    });
    const { wrapper } = await mountHttp(server.fetch);
    await fill(wrapper, { 'login-token': TOKEN });
    await submit(wrapper);

    expect(wrapper.find('[data-testid="login-error"]').text()).toContain('Too many sign-in attempts.');
    expect(wrapper.find('[data-testid="login-error-wait"]').text()).toBe('Try again in 30 s.');
    const button = () => wrapper.find<HTMLButtonElement>('[data-testid="login-submit"]').element;
    expect(button().disabled).toBe(true);

    // Submitting during the wait sends nothing.
    await submit(wrapper);
    expect(callsTo(server.fetch, '/api/v1/auth/login')).toHaveLength(1);

    vi.advanceTimersByTime(12_000);
    await settle();
    expect(wrapper.find('[data-testid="login-error-wait"]').text()).toBe('Try again in 18 s.');

    vi.advanceTimersByTime(18_000);
    await settle();
    expect(wrapper.find('[data-testid="login-error-wait"]').exists()).toBe(false);
    expect(button().disabled).toBe(false);
  });

  it('a 401 during refresh returns to login once, without a refresh loop, and signing in again restores the dashboard', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] });
    const server = receiver('relay');
    server.state.loggedIn = true;
    const { wrapper } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));

    // The admin token rotated: every read now gets 401.
    server.state.loggedIn = false;
    invalidateQueries();
    await settle();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="login-notice"]').text()).toBe('Your session ended. Sign in again.');

    // Login view is idle: minutes pass without a single further API request.
    const before = server.fetch.mock.calls.length;
    vi.advanceTimersByTime(120_000);
    await settle();
    expect(server.fetch.mock.calls.length).toBe(before);

    await fill(wrapper, { 'login-token': TOKEN });
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
  });

  it('sign out posts JSON to /auth/logout and shows the login view; a failed sign-out keeps the session', async () => {
    let fail = true;
    const server = receiver('relay', {
      '/api/v1/auth/logout': () => (fail ? json(adrError('internal_error', 'db down'), 500) : noContent()),
    });
    server.state.loggedIn = true;
    const { wrapper } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));

    await wrapper.find('[data-testid="sign-out"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="logout-error"]').text()).toContain('still signed in');
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
    await wrapper.find('[data-testid="logout-error-dismiss"]').trigger('click');
    expect(wrapper.find('[data-testid="logout-error"]').exists()).toBe(false);

    fail = false;
    await wrapper.find('[data-testid="sign-out"]').trigger('click');
    await settle();
    const calls = callsTo(server.fetch, '/api/v1/auth/logout');
    expect(calls).toHaveLength(2);
    expect(calls[1]!.init.method).toBe('POST');
    expect(new Headers(calls[1]!.init.headers).get('Content-Type')).toBe('application/json');
    expect(wrapper.find('[data-testid="login-notice"]').text()).toBe('You are signed out.');
  });

  it('showSignIn from the dashboard drops to sign-in with the notice; the next login clears it', async () => {
    const server = receiver('cloud');
    server.state.loggedIn = true;
    const { wrapper, ctx } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));

    // The server already ended the session (account deleted, #54).
    server.state.loggedIn = false;
    ctx.session!.showSignIn('account_deleted');
    await settle();
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="login-notice"]').text()).toBe('Your account was deleted. You are signed out.');

    await fill(wrapper, { 'login-email': 'a@example.com', 'login-password': PASSWORD });
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(ctx.session!.state.notice).toBeNull();
  });

  it('showSignIn while signed out only sets the notice (password reset, #81)', async () => {
    const server = receiver('cloud');
    const { wrapper, ctx } = await mountHttp(server.fetch);
    expect(wrapper.find('[data-testid="login-notice"]').exists()).toBe(false);
    ctx.session!.showSignIn('password_reset');
    await settle();
    expect(ctx.session!.state.phase).toBe('login');
    const note = wrapper.find('[data-testid="login-notice"]');
    expect(note.find('b').text()).toBe('Password changed.');
    expect(note.text()).toBe('Password changed. You were signed out everywhere. Sign in with the new password.');
  });

  it('credentialsRotated: a 401 of a request sent with the replaced cookie is ignored, a new one still counts', async () => {
    const server = receiver('cloud');
    server.state.loggedIn = true;
    const { wrapper, ctx } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    const session = ctx.session!;

    const before = session.generation();
    session.credentialsRotated();
    expect(session.generation()).not.toBe(before);
    session.unauthorized(before);
    await settle();
    expect(session.state.phase).toBe('ready');
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);

    session.unauthorized(session.generation());
    await settle();
    expect(session.state).toMatchObject({ phase: 'login', notice: 'expired' });
  });

  it('a late 401 of a read from the ended session does not end the new one', async () => {
    let releaseHeld: ((r: Response) => void) | null = null;
    let holdNext = false;
    const server = receiver('relay', {
      '/api/v1/projects': () => {
        if (holdNext) {
          holdNext = false;
          return new Promise<Response>((r) => { releaseHeld = r; });
        }
        return server.state.loggedIn ? json(adrProjects()) : unauthorized();
      },
    });
    server.state.loggedIn = true;
    const { wrapper } = await mountHttp(server.fetch);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));

    // A refresh: /projects hangs, the other reads get 401 (session expired) → login.
    holdNext = true;
    server.state.loggedIn = false;
    invalidateQueries();
    await settle();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(releaseHeld).not.toBeNull();

    await fill(wrapper, { 'login-token': TOKEN });
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));

    // The old /projects finally answers 401: it belongs to the ended session and is ignored.
    releaseHeld!(unauthorized());
    await settle();
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
    expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1);
  });

  it('a login whose cookie the browser dropped says so instead of bouncing back', async () => {
    // 204 on login, but the cookie never comes back: /me stays 401.
    const server = receiver('relay', { '/api/v1/auth/login': noContent });
    const { wrapper } = await mountHttp(server.fetch);
    await fill(wrapper, { 'login-token': TOKEN });
    await submit(wrapper);
    expect(wrapper.find('[data-testid="login-error"]').text()).toContain('did not keep the session cookie');
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(true);
    expect(callsTo(server.fetch, '/api/v1/projects')).toEqual([]);
  });

  it('fixture mode has no session: no login, no sign-out', async () => {
    const ctx = await buildApi({ mode: 'fixture', loadFixture: () => import('../src/api/fixture') });
    const m = track(await mountRoot('/home/dashboard', ctx));
    expect(m.wrapper.find('[data-testid="login"]').exists()).toBe(false);
    expect(m.wrapper.find('[data-testid="sign-out"]').exists()).toBe(false);
    expect(m.wrapper.find('.app').exists()).toBe(true);
  });
});

describe('session generations', () => {
  beforeEach(resetSingletons);

  function stubClient(meOk: boolean): SessionAuth {
    return {
      serverInfo: async () => ({ kind: 'relay', login: 'admin_token', apiVersion: 1, sinkTypes: [], analytics: false, passkeys: false, passwordlessSignup: false }),
      me: async () => meOk,
      login: async () => {},
      logout: async () => {},
      verifyEmail: async () => {},
    };
  }

  it('a 401 from a request of an older session cannot end the current one', async () => {
    const s = createSession(stubClient(true));
    await s.start();
    expect(s.state.phase).toBe('ready');
    const old = s.generation();

    s.unauthorized(old);
    expect(s.state.phase).toBe('login');
    // More 401s of the same (now ended) session change nothing.
    s.unauthorized(old);
    expect(s.state.phase).toBe('login');

    await s.login({ method: 'admin_token', adminToken: 'x' });
    expect(s.state.phase).toBe('ready');
    // A request started before the re-login answers 401 late: ignored.
    s.unauthorized(old);
    expect(s.state.phase).toBe('ready');
    s.unauthorized(s.generation());
    expect(s.state.phase).toBe('login');
  });

  it('concurrent start() calls share one boot', async () => {
    const client = stubClient(false);
    const serverInfo = vi.spyOn(client, 'serverInfo');
    const s = createSession(client);
    await Promise.all([s.start(), s.start()]);
    expect(serverInfo).toHaveBeenCalledTimes(1);
    expect(s.state.phase).toBe('login');
  });
});

describe('login rules', () => {
  const NOW = Date.UTC(2026, 11, 11, 12, 0, 0);

  it('parses Retry-After as seconds or an HTTP date', () => {
    expect(parseRetryAfter('30', NOW)).toBe(30);
    expect(parseRetryAfter(' 0 ', NOW)).toBe(0);
    expect(parseRetryAfter(new Date(NOW + 90_500).toUTCString(), NOW)).toBe(90);
    expect(parseRetryAfter(new Date(NOW - 5_000).toUTCString(), NOW)).toBe(0);
    expect(parseRetryAfter('soon', NOW)).toBeUndefined();
    expect(parseRetryAfter('-5', NOW)).toBeUndefined();
    expect(parseRetryAfter(null, NOW)).toBeUndefined();
  });

  it('describes failures without revealing which credential was wrong', () => {
    const e401 = new ApiError(401, '/api/v1/auth/login', 'unknown email', 'unauthorized');
    expect(describeLoginError(e401, 'password', NOW)).toEqual({ message: 'Email or password not accepted.', retryAt: null });
    expect(describeLoginError(e401, 'admin_token', NOW).message).toBe('Admin token not accepted.');
    const e429 = new ApiError(429, '/api/v1/auth/login', 'slow down', 'rate_limited', undefined, 42);
    expect(describeLoginError(e429, 'password', NOW)).toEqual({ message: 'Too many sign-in attempts.', retryAt: NOW + 42_000 });
    // A 429 without a usable Retry-After still waits (the limit is per minute).
    expect(describeLoginError(new ApiError(429, '/x', 'x', 'rate_limited'), 'password', NOW).retryAt).toBe(NOW + 60_000);
    expect(describeLoginError(new ApiError(0, '/x', 'Network error'), 'password', NOW).message).toMatch(/reach the server/);
    expect(describeLoginError(new ApiError(503, '/x', 'busy', 'unavailable', undefined, 5), 'password', NOW).retryAt).toBe(NOW + 5_000);
    expect(describeLoginError(new ApiError(415, '/x', 'json only', 'unsupported_media_type'), 'password', NOW).message).toBe('Sign-in failed (415).');
  });

  it('counts the wait down in whole seconds', () => {
    expect(secondsLeft(null, NOW)).toBe(0);
    expect(secondsLeft(NOW + 1, NOW)).toBe(1);
    expect(secondsLeft(NOW + 30_000, NOW)).toBe(30);
    expect(secondsLeft(NOW - 1, NOW)).toBe(0);
  });
});

describe('loginNoticeText', () => {
  it('has a text for every notice and none for null', () => {
    for (const n of ['expired', 'signed_out', 'password_reset', 'account_deleted'] as const) {
      expect(loginNoticeText(n)?.text).toBeTruthy();
    }
    expect(loginNoticeText(null)).toBeNull();
  });
});
