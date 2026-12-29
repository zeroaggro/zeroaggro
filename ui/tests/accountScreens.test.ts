import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { VERIFY_REFUSED } from '../src/domain/accountForms';
import { json } from './adrFixtures';
import { bodyOf, callsTo, fill, mountHttp, rateLimited, receiver, submit, track, unauthorized, unmountAll } from './authHarness';
import { mountRoot, resetSingletons, settle } from './helpers';

const PASSWORD = 'correct horse battery staple';
const TOKEN = `za_v_${'Q'.repeat(39)}3f9a`;
const REGISTER = '/api/v1/auth/register';
const VERIFY = '/api/v1/auth/verify-email';
const RESEND = '/api/v1/auth/resend-verification';

/** Ticks the sign-up form's Terms box (§ 305 Abs. 2 BGB). */
async function acceptTerms(wrapper: VueWrapper) {
  await wrapper.find('[data-testid="register-terms"]').setValue(true);
}

/** Everything any browser storage holds, as one string. */
function storageDump(): string {
  const dump = (s: Storage) => Array.from({ length: s.length }, (_, i) => `${s.key(i)}=${s.getItem(s.key(i)!)}`).join(';');
  return `${dump(localStorage)}|${dump(sessionStorage)}`;
}

beforeEach(() => {
  resetSingletons();
  localStorage.clear();
  sessionStorage.clear();
});
afterEach(() => {
  unmountAll();
  vi.useRealTimers();
});

describe('sign-in view links (mockup A1)', () => {
  it('cloud: links to sign-up, resend and "Forgot password?"', async () => {
    const { wrapper, router } = await mountHttp(receiver('cloud').fetch, '/');
    expect(wrapper.find('[data-testid="login-foot"]').text()).toContain('New to ZeroAggro? Create an account');
    expect(wrapper.find('[data-testid="login-foot"]').text()).toContain('Just signed up? Confirm your address with the link in the mail first.');
    expect(wrapper.find('[data-testid="login-forgot"]').attributes('href')).toBe('/forgot-password');

    await wrapper.find('[data-testid="login-register"]').trigger('click');
    await settle();
    expect(router.currentRoute.value.name).toBe('register');
    expect(wrapper.find('[data-testid="register"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
  });

  it('cloud: "Forgot password?" opens the forgot view, and "Back to sign in" returns', async () => {
    const { wrapper, router } = await mountHttp(receiver('cloud').fetch, '/');
    await wrapper.find('[data-testid="login-forgot"]').trigger('click');
    await settle();
    expect(router.currentRoute.value.name).toBe('forgot-password');
    expect(wrapper.find('[data-testid="forgot-password"]').exists()).toBe(true);
    await wrapper.find('[data-testid="forgot-back"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(true);
  });

  it.each(['/register', '/forgot-password', `/reset-password?token=za_r_x`])('relay: no sign-up links, and %s falls back to sign-in', async (path) => {
    const { wrapper, router } = await mountHttp(receiver('relay').fetch, path);
    await settle();
    expect(wrapper.find('[data-testid="login-token"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="login-foot"]').exists()).toBe(false);
    expect(router.currentRoute.value.path).toBe('/');
  });

  it('the password toggle shows and hides the typed password', async () => {
    const { wrapper } = await mountHttp(receiver('cloud').fetch, '/');
    const input = () => wrapper.find('[data-testid="login-password"]');
    const toggle = wrapper.find('[data-testid="login-password-toggle"]');
    expect(input().attributes('type')).toBe('password');
    await toggle.trigger('click');
    expect(input().attributes('type')).toBe('text');
    expect(toggle.attributes('aria-label')).toBe('Hide password');
    expect(toggle.attributes('aria-pressed')).toBe('true');
    await toggle.trigger('click');
    expect(input().attributes('type')).toBe('password');
  });
});

describe('sign-up (mockup A2)', () => {
  it('checks the password rule locally, then posts and says "Check your mail" without telling whether the email is taken', async () => {
    const server = receiver('cloud');
    const setItem = vi.spyOn(Storage.prototype, 'setItem');
    const { wrapper } = await mountHttp(server.fetch, '/register');

    await fill(wrapper, { 'register-email': ' sam@example.com ', 'register-password': 'short' });
    await submit(wrapper);
    expect(wrapper.find('[data-testid="register-password-error"]').text()).toBe('Use at least 10 characters.');
    expect(callsTo(server.fetch, REGISTER)).toEqual([]);

    await fill(wrapper, { 'register-password': PASSWORD });
    expect(wrapper.find('[data-testid="register-password-error"]').exists()).toBe(false);
    await acceptTerms(wrapper);
    await submit(wrapper);

    expect(bodyOf(server.fetch, REGISTER)).toEqual({ email: 'sam@example.com', password: PASSWORD });
    expect(wrapper.find('[data-testid="register-sent"]').text()).toContain('Check your mail');
    expect(wrapper.find('[data-testid="register-sent-to"]').text()).toBe('sam@example.com');
    expect(wrapper.find('[data-testid="register-sent"]').text()).toContain('The link works for 24 hours.');
    expect(setItem).not.toHaveBeenCalled();
    expect(storageDump()).not.toContain(PASSWORD);
    setItem.mockRestore();
  });

  it('an invitation link prefills the address (#108) and the form says to use the invited one', async () => {
    const server = receiver('cloud');
    const { wrapper } = await mountHttp(server.fetch, '/register?email=friend%2Bza%40example.com');
    expect(wrapper.find<HTMLInputElement>('[data-testid="register-email"]').element.value).toBe('friend+za@example.com');
    expect(wrapper.find('[data-testid="register-invite-note"]').text()).toContain('This address comes from your invitation link.');
    expect(wrapper.find('[data-testid="register-invite-hint"]').exists()).toBe(false);
    await fill(wrapper, { 'register-password': PASSWORD });
    await acceptTerms(wrapper);
    await submit(wrapper);
    expect(bodyOf(server.fetch, REGISTER)).toEqual({ email: 'friend+za@example.com', password: PASSWORD });
    expect(wrapper.find('[data-testid="register-sent"]').text()).toContain('by invitation only');
  });

  it('the Terms box starts unticked, blocks submitting until ticked, and links Terms and Privacy Policy', async () => {
    const server = receiver('cloud');
    const { wrapper } = await mountHttp(server.fetch, '/register?email=friend%40example.com');
    const box = wrapper.find<HTMLInputElement>('[data-testid="register-terms"]');
    expect(box.element.checked).toBe(false);
    expect(box.attributes('aria-required')).toBe('true');
    for (const [id, href] of [
      ['register-terms-link', 'https://zeroaggro.com/terms'],
      ['register-privacy-link', 'https://zeroaggro.com/privacy'],
    ]) {
      const a = wrapper.find(`[data-testid="${id}"]`);
      expect([a.attributes('href'), a.attributes('target'), a.attributes('rel')]).toEqual([href, '_blank', 'noopener noreferrer']);
    }
    expect(wrapper.find('[data-testid="register"] form').text()).toContain('I accept the Terms of Service and have read the Privacy Policy.');

    await fill(wrapper, { 'register-password': PASSWORD });
    await submit(wrapper);
    expect(callsTo(server.fetch, REGISTER)).toEqual([]);
    const err = wrapper.find('[data-testid="register-terms-error"]');
    expect(err.text()).toBe('Accept the Terms of Service to create an account.');
    expect(err.attributes('role')).toBe('alert');
    expect(box.attributes('aria-invalid')).toBe('true');
    expect(box.attributes('aria-describedby')).toBe(err.attributes('id'));

    await acceptTerms(wrapper);
    expect(wrapper.find('[data-testid="register-terms-error"]').exists()).toBe(false);
    expect(box.attributes('aria-invalid')).toBeUndefined();
    await submit(wrapper);
    expect(bodyOf(server.fetch, REGISTER)).toEqual({ email: 'friend@example.com', password: PASSWORD });
    expect(wrapper.find('[data-testid="register-sent"]').exists()).toBe(true);
  });

  it.each(['/register', '/register?email=', '/register?email=a&email=b'])('%s leaves the address empty', async (path) => {
    const { wrapper } = await mountHttp(receiver('cloud').fetch, path);
    expect(wrapper.find<HTMLInputElement>('[data-testid="register-email"]').element.value).toBe('');
  });

  it('429: says the wait in minutes and blocks submitting', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = receiver('cloud', { [REGISTER]: () => rateLimited(38 * 60) });
    const { wrapper } = await mountHttp(server.fetch, '/register');
    await fill(wrapper, { 'register-email': 'sam@example.com', 'register-password': PASSWORD });
    await acceptTerms(wrapper);
    await submit(wrapper);
    expect(wrapper.find('[data-testid="register-error"]').text()).toBe('Too many sign-ups from this connection.');
    expect(wrapper.find('[data-testid="register-error-wait"]').text()).toBe('Try again in 38 min.');
    expect(wrapper.find<HTMLButtonElement>('[data-testid="register-submit"]').element.disabled).toBe(true);
    // The password stays for the retry.
    expect(wrapper.find<HTMLInputElement>('[data-testid="register-password"]').element.value).toBe(PASSWORD);
    await submit(wrapper);
    expect(callsTo(server.fetch, REGISTER)).toHaveLength(1);
  });
});

describe('confirm email (mockup A3)', () => {
  it('from the mail link: drops the token from the address, signs in, and welcomes on the dashboard', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const server = receiver('cloud');
    const { wrapper, router, ctx } = await mountHttp(server.fetch, `/verify?token=${TOKEN}`);
    await settle();

    expect(router.currentRoute.value.name).toBe('verify');
    expect(router.currentRoute.value.query.token).toBeUndefined();
    expect(wrapper.find('[data-testid="verify-link-token"]').text()).toBe('Token from your link za_v_••••3f9a');
    expect(wrapper.find('[data-testid="verify-token"]').exists()).toBe(false);

    await fill(wrapper, { 'verify-email': 'sam@example.com', 'verify-password': PASSWORD });
    await submit(wrapper);

    expect(bodyOf(server.fetch, VERIFY)).toEqual({ email: 'sam@example.com', password: PASSWORD, token: TOKEN });
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(router.currentRoute.value.path).toBe('/home/dashboard');
    expect(wrapper.find('[data-testid="welcome"]').text()).toBe('Email confirmed. You’re signed in.');
    expect(storageDump()).not.toContain(TOKEN);

    vi.advanceTimersByTime(6000);
    await settle();
    expect(wrapper.find('[data-testid="welcome"]').exists()).toBe(false);
    expect(ctx.session!.state.welcome).toBeNull();
  });

  it('every refusal reads the same and offers a new link; the token stays for the retry', async () => {
    const server = receiver('cloud', { [VERIFY]: unauthorized });
    const { wrapper } = await mountHttp(server.fetch, `/verify?token=${TOKEN}`);
    await fill(wrapper, { 'verify-email': 'sam@example.com', 'verify-password': PASSWORD });
    await submit(wrapper);

    expect(wrapper.find('[data-testid="verify-error"]').text()).toBe(VERIFY_REFUSED);
    const link = wrapper.find('.login-error a');
    expect(link.text()).toBe('Get a new link');
    expect(link.attributes('href')).toBe('/resend-verification');
    expect(wrapper.find('[data-testid="verify-link-token"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
  });

  it('without a link token: asks for it, refuses a non-token, and takes a pasted link', async () => {
    const server = receiver('cloud');
    const { wrapper } = await mountHttp(server.fetch, '/verify');
    await fill(wrapper, { 'verify-token': 'abc', 'verify-email': 'sam@example.com', 'verify-password': PASSWORD });
    await submit(wrapper);
    expect(wrapper.find('[data-testid="verify-token-error"]').text()).toContain('it starts with za_v_');
    expect(callsTo(server.fetch, VERIFY)).toEqual([]);

    await fill(wrapper, { 'verify-token': `https://app.example.com/#/verify?token=${TOKEN}` });
    await submit(wrapper);
    expect(bodyOf(server.fetch, VERIFY)).toMatchObject({ token: TOKEN });
    await vi.waitFor(() => expect(wrapper.find('[data-testid="welcome"]').exists()).toBe(true));
  });

  it('a signed-in browser opening a logged-out screen lands on its dashboard', async () => {
    const server = receiver('cloud');
    server.state.loggedIn = true;
    const { wrapper, router } = await mountHttp(server.fetch, '/register');
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(router.currentRoute.value.path).toBe('/home/dashboard');
    expect(wrapper.find('[data-testid="register"]').exists()).toBe(false);
  });

  it('forgot and reset password render for a signed-in browser too, outside the dashboard (#81)', async () => {
    const server = receiver('cloud');
    server.state.loggedIn = true;
    for (const path of ['/forgot-password', '/reset-password?token=za_r_x']) {
      const { wrapper, router } = await mountHttp(server.fetch, path);
      await settle();
      expect(router.currentRoute.value.path).toBe(path.split('?')[0]);
      expect(wrapper.find(`[data-testid="${path.slice(1).split('?')[0]}"]`).exists()).toBe(true);
      expect(wrapper.find('.app').exists()).toBe(false);
      unmountAll();
    }
  });

  it('a reset from a mail link while signed in drops this tab to sign-in with the notice', async () => {
    const server = receiver('cloud', {
      // The server ends every session, this browser's included.
      '/api/v1/auth/reset-password': () => {
        server.state.loggedIn = false;
        return new Response(null, { status: 204 });
      },
    });
    server.state.loggedIn = true;
    const { wrapper, router } = await mountHttp(server.fetch, '/reset-password?token=za_r_mailed');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/reset-password');
    await fill(wrapper, { 'reset-password-input': PASSWORD });
    await submit(wrapper);
    expect(bodyOf(server.fetch, '/api/v1/auth/reset-password')).toEqual({ token: 'za_r_mailed', password: PASSWORD });
    expect(router.currentRoute.value.path).toBe('/');
    expect(wrapper.find('[data-testid="login-notice"]').text()).toContain('Password changed.');
  });

  it.each(['/verify', '/forgot-password', '/reset-password'])('fixture mode has no logged-out screens (%s)', async (path) => {
    const ctx = await buildApi({ mode: 'fixture', loadFixture: () => import('../src/api/fixture') });
    const m = track(await mountRoot(path, ctx));
    await vi.waitFor(() => expect(m.router.currentRoute.value.name).toBe('dashboard'));
    expect(m.wrapper.find('[data-testid="verify"]').exists()).toBe(false);
  });
});

describe('resend confirmation (mockup A4)', () => {
  it('posts the email and says the same whether or not it needed a link', async () => {
    const server = receiver('cloud');
    const { wrapper } = await mountHttp(server.fetch, '/resend-verification');
    await fill(wrapper, { 'resend-email': 'sam@example.com' });
    await submit(wrapper);
    expect(bodyOf(server.fetch, RESEND)).toEqual({ email: 'sam@example.com' });
    expect(wrapper.find('[data-testid="resend-sent"]').text()).toContain(
      'If sam@example.com has an account that still needs confirming, we sent a new link.',
    );
  });

  it('429: says the wait in minutes', async () => {
    const server = receiver('cloud', { [RESEND]: () => rateLimited(21 * 60) });
    const { wrapper } = await mountHttp(server.fetch, '/resend-verification');
    await fill(wrapper, { 'resend-email': 'sam@example.com' });
    await submit(wrapper);
    expect(wrapper.find('[data-testid="resend-error"]').text()).toBe('Too many requests from this connection.');
    expect(wrapper.find('[data-testid="resend-error-wait"]').text()).toBe('Try again in 21 min.');
  });
});

describe('session.verifyEmail', () => {
  it('signs in like login: clears a pending notice, sets the welcome; signing out clears the welcome', async () => {
    const server = receiver('cloud');
    const { ctx } = await mountHttp(server.fetch, '/');
    const session = ctx.session!;
    session.showSignIn('password_reset');
    await session.verifyEmail({ email: 'sam@example.com', password: PASSWORD, token: TOKEN });
    expect(session.state).toMatchObject({ phase: 'ready', notice: null, welcome: 'email_verified' });
    await session.logout();
    expect(session.state).toMatchObject({ phase: 'login', notice: 'signed_out', welcome: null });
    await session.login({ method: 'password', email: 'sam@example.com', password: PASSWORD });
    expect(session.state.welcome).toBeNull();
  });

  it('a dropped cookie fails like login and stays signed out', async () => {
    const server = receiver('cloud', { [VERIFY]: () => json({ user: { id: 'u1', email: 'sam@example.com' } }) });
    const { ctx } = await mountHttp(server.fetch, '/');
    await expect(ctx.session!.verifyEmail({ email: 'sam@example.com', password: PASSWORD, token: TOKEN })).rejects.toThrow(
      'The browser did not keep the session cookie',
    );
    expect(ctx.session!.state).toMatchObject({ phase: 'login', welcome: null });
  });
});
