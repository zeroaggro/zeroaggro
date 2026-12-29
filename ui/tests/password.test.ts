import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { defineComponent, h } from 'vue';
import { createMemoryHistory, RouterView, type Router } from 'vue-router';
import { createAuthClient, type AuthClient } from '../src/api/auth';
import { ApiError } from '../src/api/errors';
import { createFixtureApi, createFixtureAuthClient, FIXTURE_DEAD_RESET_TOKEN, FIXTURE_WRONG_PASSWORD } from '../src/api/fixture';
import PasswordCard from '../src/components/account/PasswordCard.vue';
import { API_KEY } from '../src/composables/useApi';
import { describePasswordError, MIN_PASSWORD_LEN, newPasswordProblem, waitParts } from '../src/domain/password';
import { createAppRouter } from '../src/router';
import { adrError, fakeServer, json } from './adrFixtures';
import './helpers'; // warms the lazy views

const NOW = 1_800_000_000_000;
const TOKEN = 'za_r_0123456789abcdef';
const GOOD = 'correct horse battery';

const noContent = () => new Response(null, { status: 204 });
const limited = (sec: string) =>
  new Response(JSON.stringify(adrError('rate_limited', 'slow down')), { status: 429, headers: { 'Retry-After': sec } });

function sentBody(fetch: { mock: { calls: unknown[][] } }, i = 0) {
  const [url, init] = fetch.mock.calls[i] as [string, RequestInit];
  return { url, method: init.method, headers: init.headers as Record<string, string>, body: JSON.parse(String(init.body)) as unknown };
}

describe('AuthClient password endpoints', () => {
  it('posts the exact cloud paths and JSON bodies', async () => {
    const server = fakeServer({
      '/api/v1/auth/forgot-password': () => json({ status: 'reset_sent' }, 202),
      '/api/v1/auth/reset-password': noContent,
      '/api/v1/auth/change-password': noContent,
    });
    const auth = createAuthClient({ fetch: server.fetch });

    await auth.forgotPassword('mara@example.com');
    await auth.resetPassword(TOKEN, GOOD);
    await auth.changePassword('old password!', GOOD);

    expect(sentBody(server.fetch, 0)).toMatchObject({
      url: '/api/v1/auth/forgot-password',
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: { email: 'mara@example.com' },
    });
    expect(sentBody(server.fetch, 1)).toMatchObject({ url: '/api/v1/auth/reset-password', body: { token: TOKEN, password: GOOD } });
    expect(sentBody(server.fetch, 2)).toMatchObject({
      url: '/api/v1/auth/change-password',
      body: { current_password: 'old password!', new_password: GOOD },
    });
  });

  it('surfaces status, field and Retry-After of the error envelope', async () => {
    const server = fakeServer({
      '/api/v1/auth/forgot-password': () => limited('1440'),
      '/api/v1/auth/reset-password': () => json(adrError('unauthorized', 'invalid or expired reset token'), 401),
      '/api/v1/auth/change-password': () => json(adrError('invalid_request', 'wrong password', 'current_password'), 400),
    });
    const auth = createAuthClient({ fetch: server.fetch });

    await expect(auth.forgotPassword('a@example.com')).rejects.toMatchObject({ status: 429, code: 'rate_limited', retryAfterSec: 1440 });
    await expect(auth.resetPassword(TOKEN, GOOD)).rejects.toMatchObject({ status: 401, code: 'unauthorized' });
    await expect(auth.changePassword('x', GOOD)).rejects.toMatchObject({ status: 400, code: 'invalid_request', field: 'current_password' });
  });

  it('the fixture stand-in refuses only the demo dead token and wrong password', async () => {
    const auth = createFixtureAuthClient();
    await expect(auth.forgotPassword('a@example.com')).resolves.toBeUndefined();
    await expect(auth.resetPassword(TOKEN, GOOD)).resolves.toBeUndefined();
    await expect(auth.resetPassword(FIXTURE_DEAD_RESET_TOKEN, GOOD)).rejects.toMatchObject({ status: 401 });
    await expect(auth.changePassword(FIXTURE_WRONG_PASSWORD, GOOD)).rejects.toMatchObject({ status: 400, field: 'current_password' });
    await expect(auth.changePassword('right one', GOOD)).resolves.toBeUndefined();
  });
});

describe('domain/password rules', () => {
  it('mirrors the server policy: 10 characters (code points), 1024 bytes', () => {
    expect(MIN_PASSWORD_LEN).toBe(10);
    expect(newPasswordProblem('123456789')).toBe('Use at least 10 characters.');
    expect(newPasswordProblem('1234567890')).toBeNull();
    // Ten emoji are 20 UTF-16 units but 10 characters, as the server's RuneCount sees them.
    expect(newPasswordProblem('😀'.repeat(9))).toBe('Use at least 10 characters.');
    expect(newPasswordProblem('😀'.repeat(10))).toBeNull();
    expect(newPasswordProblem('x'.repeat(1024))).toBeNull();
    expect(newPasswordProblem('x'.repeat(1025))).toBe('This password is too long.');
  });

  const err = (status: number, code = 'internal_error', field?: string, retry?: number) =>
    new ApiError(status, '/p', 'm', code as never, field, retry);

  it('maps 429 to a wait from Retry-After, or the default when it is missing', () => {
    expect(describePasswordError('forgot', err(429, 'rate_limited', undefined, 1440), NOW)).toEqual({
      kind: 'form', message: 'Too many requests.', retryAt: NOW + 1_440_000,
    });
    expect(describePasswordError('change', err(429, 'rate_limited'), NOW)).toEqual({ kind: 'form', message: 'Too many attempts.', retryAt: NOW + 60_000 });
  });

  it('every reset 401 is the one invalid-link screen; a change 401 is not', () => {
    expect(describePasswordError('reset', err(401, 'unauthorized'), NOW)).toEqual({ kind: 'invalid_link' });
    expect(describePasswordError('change', err(401, 'unauthorized'), NOW)).toMatchObject({ kind: 'form' });
  });

  it('puts 400s on the field they concern', () => {
    expect(describePasswordError('change', err(400, 'invalid_request', 'current_password'), NOW)).toEqual({
      kind: 'field', field: 'current_password', message: 'Current password not accepted.',
    });
    expect(describePasswordError('change', err(400, 'invalid_request'), NOW)).toMatchObject({ kind: 'field', field: 'new_password' });
    expect(describePasswordError('reset', err(400, 'invalid_request'), NOW)).toMatchObject({ kind: 'field', field: 'new_password' });
    expect(describePasswordError('forgot', err(400, 'invalid_request'), NOW)).toMatchObject({ kind: 'field', field: 'email' });
  });

  it('names network and server failures per screen', () => {
    expect(describePasswordError('forgot', err(0), NOW)).toEqual({
      kind: 'form', message: 'Couldn’t reach the server. Check the connection and try again.', retryAt: null,
    });
    expect(describePasswordError('reset', err(503, 'unavailable', undefined, 5), NOW)).toEqual({
      kind: 'form', message: 'The server couldn’t save the password right now (503). Your link still works; try again.', retryAt: NOW + 5000,
    });
    expect(describePasswordError('change', err(500), NOW)).toMatchObject({ message: expect.stringContaining('Nothing changed') });
    expect(describePasswordError('change', new Error('boom'), NOW)).toMatchObject({ kind: 'form', retryAt: null });
  });

  it('shows waits in seconds up to 90 s, then in whole minutes', () => {
    expect(waitParts(42)).toEqual({ n: 42, unit: 's' });
    expect(waitParts(90)).toEqual({ n: 90, unit: 's' });
    expect(waitParts(91)).toEqual({ n: 2, unit: 'min' });
    expect(waitParts(1440)).toEqual({ n: 24, unit: 'min' });
  });
});

describe('password screens', () => {
  let wrapper: VueWrapper | null = null;
  let auth: { [K in keyof AuthClient]: ReturnType<typeof vi.fn> };
  let session: (Record<'generation' | 'unauthorized' | 'showSignIn' | 'credentialsRotated', ReturnType<typeof vi.fn>> & { state: unknown }) | null;
  let router: Router;

  function mockSession(generation = 1) {
    return {
      // A cloud session that is not signed in yet (the reset screen's state).
      state: { phase: 'login', server: { kind: 'cloud' } },
      generation: vi.fn().mockReturnValue(generation),
      unauthorized: vi.fn(),
      showSignIn: vi.fn(),
      credentialsRotated: vi.fn(),
    };
  }
  function ctx() {
    return { ...createFixtureApi(), session: session as never, now: () => Date.now(), auth: auth as unknown as AuthClient };
  }
  /** Mounts `component` with the app's routes (memory history) and the mocked API context. */
  function mountWith<T>(component: T) {
    wrapper = mount(component as never, {
      attachTo: document.body,
      global: { plugins: [router], provide: { [API_KEY as symbol]: ctx() } },
    });
    return wrapper;
  }
  /** Opens `path` (after `/`, so there is an entry to go back to) and renders the routed view. */
  async function open(path: string) {
    await router.push('/');
    await router.push(path);
    const w = mountWith(defineComponent({ render: () => h(RouterView) }));
    await flushPromises();
    return w;
  }

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(NOW);
    session = null;
    router = createAppRouter(createMemoryHistory());
    auth = {
      serverInfo: vi.fn(), me: vi.fn(), login: vi.fn(), logout: vi.fn(),
      register: vi.fn(), registerWithPasskey: vi.fn(), resendVerification: vi.fn(), verifyEmail: vi.fn(),
      inspectInvite: vi.fn(), signUpWithInvite: vi.fn(),
      forgotPassword: vi.fn().mockResolvedValue(undefined),
      resetPassword: vi.fn().mockResolvedValue(undefined),
      changePassword: vi.fn().mockResolvedValue(undefined),
      exportAccount: vi.fn(), deletionPreview: vi.fn(), deleteAccount: vi.fn(),
    };
  });
  afterEach(() => {
    wrapper?.unmount();
    wrapper = null;
    vi.useRealTimers();
    document.body.innerHTML = '';
  });

  describe('forgot password (C1)', () => {
    it('shows the neutral notice with the typed address', async () => {
      const w = await open('/forgot-password');
      await w.find('[data-testid="forgot-email"]').setValue('  mara@example.com ');
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(auth.forgotPassword).toHaveBeenCalledWith('mara@example.com');
      expect(w.find('[data-testid="forgot-sent-email"]').text()).toBe('mara@example.com');
      await w.find('[data-testid="forgot-back"]').trigger('click');
      await flushPromises();
      expect(router.currentRoute.value.path).toBe('/');
    });

    it('rate limited: disables the form and counts down in minutes', async () => {
      auth.forgotPassword.mockRejectedValue(new ApiError(429, '/p', 'slow', 'rate_limited', undefined, 1440));
      const w = await open('/forgot-password');
      await w.find('[data-testid="forgot-email"]').setValue('mara@example.com');
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(w.find('[data-testid="forgot-error"]').text()).toBe('Too many requests.');
      expect(w.find('[data-testid="forgot-error-wait"]').text()).toBe('Try again in 24 min.');
      expect(w.find('[data-testid="forgot-submit"]').attributes('disabled')).toBeDefined();

      await vi.advanceTimersByTimeAsync(1_440_000);
      expect(w.find('[data-testid="forgot-error-wait"]').exists()).toBe(false);
      expect(w.find('[data-testid="forgot-submit"]').attributes('disabled')).toBeUndefined();
    });

    it('network error stays on the form', async () => {
      auth.forgotPassword.mockRejectedValue(new ApiError(0, '/p', 'offline'));
      const w = await open('/forgot-password');
      await w.find('[data-testid="forgot-email"]').setValue('mara@example.com');
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(w.find('[data-testid="forgot-error"]').text()).toContain('Couldn’t reach the server');
      expect(w.find('[data-testid="forgot-sent"]').exists()).toBe(false);
    });
  });

  describe('reset password (C2)', () => {
    it('reads the token from the link, drops it from the address without a new history entry, and still sends it', async () => {
      const w = await open(`/reset-password?token=${TOKEN}&from=mail`);
      expect(router.currentRoute.value.fullPath).toBe('/reset-password?from=mail');
      expect(w.find('[data-testid="reset-invalid"]').exists()).toBe(false);

      await w.find('[data-testid="reset-password-input"]').setValue(GOOD);
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(auth.resetPassword).toHaveBeenCalledWith(TOKEN, GOOD);
      expect(router.currentRoute.value.fullPath).toBe('/');

      // The link's entry was replaced, not pushed: no history entry holds the token.
      router.back();
      await flushPromises();
      expect(router.currentRoute.value.fullPath).toBe('/reset-password?from=mail');
      router.back();
      await flushPromises();
      expect(router.currentRoute.value.fullPath).toBe('/');
    });

    it('success shows sign-in with the reset notice and goes to /', async () => {
      session = mockSession();
      const w = await open(`/reset-password?token=${TOKEN}`);
      await w.find('[data-testid="reset-password-input"]').setValue(GOOD);
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(session.showSignIn).toHaveBeenCalledWith('password_reset');
      expect(router.currentRoute.value.path).toBe('/');
    });

    it('fixture mode (no session) just goes to /', async () => {
      const w = await open(`/reset-password?token=${TOKEN}`);
      await w.find('[data-testid="reset-password-input"]').setValue(GOOD);
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(auth.resetPassword).toHaveBeenCalledWith(TOKEN, GOOD);
      expect(router.currentRoute.value.path).toBe('/');
    });

    it('checks the length before sending', async () => {
      const w = await open(`/reset-password?token=${TOKEN}`);
      await w.find('[data-testid="reset-password-input"]').setValue('short');
      await w.find('form').trigger('submit');
      expect(auth.resetPassword).not.toHaveBeenCalled();
      expect(w.find('[data-testid="reset-password-input-error"]').text()).toBe('Use at least 10 characters.');
    });

    it('every 401 is the one "link no longer works" screen with a way to a new link', async () => {
      auth.resetPassword.mockRejectedValue(new ApiError(401, '/p', 'invalid', 'unauthorized'));
      const w = await open(`/reset-password?token=${TOKEN}`);
      await w.find('[data-testid="reset-password-input"]').setValue(GOOD);
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(w.find('[data-testid="reset-invalid"]').text()).toContain('This link no longer works');
      await w.find('[data-testid="reset-new-link"]').trigger('click');
      await flushPromises();
      expect(router.currentRoute.value.name).toBe('forgot-password');
    });

    it('a link without a token goes straight to the invalid-link screen; "Back to sign in" goes to /', async () => {
      const w = await open('/reset-password');
      expect(w.find('[data-testid="reset-invalid"]').exists()).toBe(true);
      await w.find('[data-testid="reset-back"]').trigger('click');
      await flushPromises();
      expect(router.currentRoute.value.path).toBe('/');
    });

    it('a signed-in browser is offered the way back to the dashboard, not to sign-in', async () => {
      session = { state: { phase: 'ready' } } as never;
      const w = await open('/reset-password');
      expect(w.find('[data-testid="reset-back"]').text()).toBe('Back to the dashboard');
      wrapper?.unmount();
      session = null;
      const signedOut = await open('/reset-password');
      expect(signedOut.find('[data-testid="reset-back"]').text()).toBe('Back to sign in');
    });

    it('server error keeps the form and says the link still works', async () => {
      auth.resetPassword.mockRejectedValue(new ApiError(503, '/p', 'down', 'unavailable'));
      const w = await open(`/reset-password?token=${TOKEN}`);
      await w.find('[data-testid="reset-password-input"]').setValue(GOOD);
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(w.find('[data-testid="reset-error"]').text()).toContain('Your link still works');
      expect(w.find('[data-testid="reset-submit"]').attributes('disabled')).toBeUndefined();
    });

    it('the show-password toggle reveals the typed value', async () => {
      const w = await open(`/reset-password?token=${TOKEN}`);
      const input = w.find('[data-testid="reset-password-input"]');
      expect(input.attributes('type')).toBe('password');
      await w.find('[data-testid="reset-password-input-toggle"]').trigger('click');
      expect(input.attributes('type')).toBe('text');
    });
  });

  describe('change password card (C3)', () => {
    async function openAndFill(w: VueWrapper, current: string, next: string) {
      await w.find('[data-testid="pw-open"]').trigger('click');
      await w.find('[data-testid="pw-current"]').setValue(current);
      await w.find('[data-testid="pw-new"]').setValue(next);
      await w.find('form').trigger('submit');
      await flushPromises();
    }

    it('collapsed → form → saved, and clears both passwords', async () => {
      const w = mountWith(PasswordCard);
      expect(w.find('form').exists()).toBe(false);
      await openAndFill(w, 'old password!', GOOD);
      expect(auth.changePassword).toHaveBeenCalledWith('old password!', GOOD);
      expect(w.find('[data-testid="pw-saved"]').text()).toContain('this one stays signed in');
      await w.find('[data-testid="pw-open"]').trigger('click');
      expect((w.find('[data-testid="pw-current"]').element as HTMLInputElement).value).toBe('');
      expect((w.find('[data-testid="pw-new"]').element as HTMLInputElement).value).toBe('');
    });

    it('a wrong current password marks only that field', async () => {
      auth.changePassword.mockRejectedValue(new ApiError(400, '/p', 'wrong password', 'invalid_request', 'current_password'));
      const w = mountWith(PasswordCard);
      await openAndFill(w, 'not it at all', GOOD);
      expect(w.find('[data-testid="pw-current-error"]').text()).toBe('Current password not accepted.');
      expect(w.find('[data-testid="pw-current"]').attributes('aria-invalid')).toBe('true');
      expect(w.find('[data-testid="pw-new-error"]').exists()).toBe(false);
      expect(w.find('[data-testid="pw-new"]').attributes('aria-invalid')).toBeUndefined();
      expect(w.find('[data-testid="pw-error"]').exists()).toBe(false);
    });

    it('an empty current password never reaches the server', async () => {
      const w = mountWith(PasswordCard);
      await openAndFill(w, '', GOOD);
      expect(auth.changePassword).not.toHaveBeenCalled();
      expect(w.find('[data-testid="pw-current-error"]').text()).toBe('Enter your current password.');
    });

    it('a 401 tells the session (under the generation the request started in) so sign-in shows', async () => {
      session = mockSession(7);
      auth.changePassword.mockImplementation(async () => {
        session!.generation.mockReturnValue(8);
        throw new ApiError(401, '/p', 'session ended', 'unauthorized');
      });
      const w = mountWith(PasswordCard);
      await openAndFill(w, 'old password!', GOOD);
      expect(session.unauthorized).toHaveBeenCalledWith(7);
      expect(w.find('[data-testid="pw-error"]').text()).toBe('Your session ended. Sign in again.');
    });

    it('other failures leave the session alone', async () => {
      session = mockSession();
      auth.changePassword.mockRejectedValue(new ApiError(400, '/p', 'wrong password', 'invalid_request', 'current_password'));
      const w = mountWith(PasswordCard);
      await openAndFill(w, 'not it at all', GOOD);
      expect(session.unauthorized).not.toHaveBeenCalled();
      expect(session.credentialsRotated).not.toHaveBeenCalled();
    });

    it('a successful change tells the session its cookie was rotated', async () => {
      session = mockSession();
      const w = mountWith(PasswordCard);
      await openAndFill(w, 'old password!', GOOD);
      expect(session.credentialsRotated).toHaveBeenCalledTimes(1);
      expect(session.unauthorized).not.toHaveBeenCalled();
    });

    it('"Forgot it?" opens the forgot-password route', async () => {
      await router.push('/account');
      const w = mountWith(PasswordCard);
      await w.find('[data-testid="pw-forgot"]').trigger('click');
      await flushPromises();
      expect(router.currentRoute.value.name).toBe('forgot-password');
    });

    it('too short never reaches the server', async () => {
      const w = mountWith(PasswordCard);
      await openAndFill(w, 'old password!', 'short');
      expect(auth.changePassword).not.toHaveBeenCalled();
      expect(w.find('[data-testid="pw-new-error"]').text()).toBe('Use at least 10 characters.');
      expect(w.find('[data-testid="pw-current-error"]').exists()).toBe(false);
    });

    it('rate limited and server errors show below the form', async () => {
      auth.changePassword.mockRejectedValueOnce(new ApiError(429, '/p', 'slow', 'rate_limited', undefined, 37));
      const w = mountWith(PasswordCard);
      await openAndFill(w, 'old password!', GOOD);
      expect(w.find('[data-testid="pw-error"]').text()).toBe('Too many attempts.');
      expect(w.find('[data-testid="pw-error-wait"]').text()).toBe('Try again in 37 s.');
      expect(w.find('[data-testid="pw-submit"]').attributes('disabled')).toBeDefined();

      await vi.advanceTimersByTimeAsync(37_000);
      auth.changePassword.mockRejectedValueOnce(new ApiError(503, '/p', 'down', 'unavailable'));
      await w.find('form').trigger('submit');
      await flushPromises();
      expect(w.find('[data-testid="pw-error"]').text()).toContain('Nothing changed; try again.');
    });

    it('cancel collapses and forgets what was typed', async () => {
      const w = mountWith(PasswordCard);
      await w.find('[data-testid="pw-open"]').trigger('click');
      await w.find('[data-testid="pw-current"]').setValue('typed');
      await w.find('[data-testid="pw-cancel"]').trigger('click');
      expect(w.find('form').exists()).toBe(false);
      await w.find('[data-testid="pw-open"]').trigger('click');
      expect((w.find('[data-testid="pw-current"]').element as HTMLInputElement).value).toBe('');
    });
  });
});
