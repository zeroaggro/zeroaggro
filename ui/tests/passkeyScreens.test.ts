/**
 * The passkey screens (#238, approved mockup docs/mockups/zeroaggro-passkeys.html A1–A4, D),
 * mounted in http mode against a fake cloud with a fake browser prompt behind the WebAuthnBrowser
 * seam: capability gates, the ceremonies' wire calls, and every outcome the mockup draws.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { PASSKEY_CLONED, PASSKEY_NOT_ACCEPTED, RECOVER_LINK_DEAD, VERIFY_LINK_DEAD } from '../src/domain/passkeys';
import { adrCloudMe, adrDeletionPreview, adrError, adrProjects, adrSources, fakeServer, json, signedIn } from './adrFixtures';
import { bodyOf, callsTo, fill, mountHttp, rateLimited, receiver, submit, unauthorized, unmountAll, type Route } from './authHarness';
import { resetSingletons, settle } from './helpers';
import {
  AUTH_CREDENTIAL,
  creationBegin,
  fakeWebAuthn,
  meWith,
  mountWithPasskeys,
  passkeyServerInfo,
  REG_CREDENTIAL,
  requestBegin,
  wirePasskey,
} from './passkeyHarness';

const PASSWORD = 'correct horse battery staple';
const V_TOKEN = `za_v_${'Q'.repeat(39)}3f9a`;
const R_TOKEN = `za_r_${'R'.repeat(39)}91c2`;
const A = '/api/v1';

const noContent = () => new Response(null, { status: 204 });
const err = (status: number, code: string, field?: string) => () => json(adrError(code, 'refused', field), status);
const $ = (w: VueWrapper, id: string) => w.find(`[data-testid="${id}"]`);
const click = async (w: VueWrapper, id: string) => {
  await $(w, id).trigger('click');
  await settle();
};

beforeEach(() => {
  resetSingletons();
});
afterEach(() => {
  unmountAll();
  vi.useRealTimers();
});

/** A logged-out cloud with passkeys; the sign-in and verify finishes set the session. */
function pkReceiver(routes: Record<string, Route> = {}, passwordless = true) {
  const server = receiver('cloud', {
    '/api/v1/server': passkeyServerInfo(passwordless),
    [`${A}/auth/passkey/login/begin`]: requestBegin('login'),
    [`${A}/auth/passkey/login/finish`]: () => {
      server.state.loggedIn = true;
      return json({ user: { id: 'u1', email: 'a@example.com' } });
    },
    [`${A}/auth/verify-email/passkey/begin`]: creationBegin('verify'),
    [`${A}/auth/verify-email/passkey/finish`]: () => {
      server.state.loggedIn = true;
      return json({ user: { id: 'u1', email: 'a@example.com' } });
    },
    [`${A}/auth/recover/passkey/begin`]: creationBegin('recover'),
    [`${A}/auth/recover/passkey/finish`]: () => {
      server.state.loggedIn = true;
      return json({ user: { id: 'u1', email: 'a@example.com' } });
    },
    [`${A}/auth/reset-password`]: noContent,
    [`${A}/auth/forgot-password`]: () => json({ status: 'ok' }, 202),
    ...routes,
  });
  return server;
}

/* ═════════════════ A1 · Sign in ═════════════════ */

describe('A1 sign-in with a passkey', () => {
  it('leads with the passkey button above the password form, and signs in with a discoverable passkey', async () => {
    const server = pkReceiver();
    const wa = fakeWebAuthn();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/', wa.browser);
    expect($(wrapper, 'login-passkey').text()).toBe('Sign in with a passkey');
    expect(wrapper.find('.or').text()).toBe('or with your password');
    expect($(wrapper, 'login-submit').classes()).not.toContain('primary');
    expect($(wrapper, 'login-passkey-lost').text()).toBe('Lost your passkey?');

    await click(wrapper, 'login-passkey');
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
    expect($(wrapper, 'welcome').text()).toBe('Signed in with your passkey.');
    expect(bodyOf(server.fetch, `${A}/auth/passkey/login/begin`)).toEqual({});
    expect(bodyOf(server.fetch, `${A}/auth/passkey/login/finish`)).toEqual({ challenge_id: 'login', response: AUTH_CREDENTIAL });
    expect(wa.calls.map((c) => c.kind)).toEqual(['get']);
  });

  it('while the prompt is open: waiting button, help line, the password form disabled', async () => {
    const server = pkReceiver();
    const wa = fakeWebAuthn();
    const held = wa.hold();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/', wa.browser);
    await click(wrapper, 'login-passkey');
    expect($(wrapper, 'login-passkey').text()).toBe('Waiting for your passkey…');
    expect($(wrapper, 'login-passkey').attributes('disabled')).toBeDefined();
    expect($(wrapper, 'login-passkey-waiting').text()).toContain('touch your security key');
    expect(wrapper.find('fieldset.pk-fs').attributes('disabled')).toBeDefined();
    held.release();
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
  });

  it('a cancelled prompt is a calm note, not an error; the password form still works', async () => {
    const server = pkReceiver();
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const { wrapper } = await mountWithPasskeys(server.fetch, '/', wa.browser);
    await click(wrapper, 'login-passkey');
    expect($(wrapper, 'login-passkey-error-cancelled').text()).toBe(
      'No passkey was used. The prompt was cancelled or timed out. Try again, or sign in with your password.',
    );
    expect(wrapper.find('[role="alert"]').exists()).toBe(false);
    expect(callsTo(server.fetch, `${A}/auth/passkey/login/finish`)).toEqual([]);
    await fill(wrapper, { 'login-email': 'a@example.com', 'login-password': PASSWORD });
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'login').exists()).toBe(false));
  });

  it.each([
    ['refused (401)', err(401, 'unauthorized'), PASSKEY_NOT_ACCEPTED, true],
    ['possibly copied (403)', err(403, 'forbidden'), PASSKEY_CLONED, false],
  ])('a %s passkey says so in red', async (_name, finish, message, recoverLink) => {
    const server = pkReceiver({ [`${A}/auth/passkey/login/finish`]: finish });
    const { wrapper } = await mountWithPasskeys(server.fetch, '/', fakeWebAuthn().browser);
    await click(wrapper, 'login-passkey');
    expect($(wrapper, 'login-passkey-error').text()).toBe(message);
    expect($(wrapper, 'login-passkey-error-link').exists()).toBe(recoverLink);
    if (recoverLink) expect($(wrapper, 'login-passkey-error-link').text()).toBe('Recover your account');
    expect($(wrapper, 'login').exists()).toBe(true);
  });

  it('429 and 503 count down and keep the passkey button disabled', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = pkReceiver({ [`${A}/auth/passkey/login/begin`]: () => rateLimited(90) });
    const wa = fakeWebAuthn();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/', wa.browser);
    await click(wrapper, 'login-passkey');
    expect($(wrapper, 'login-passkey-error').text()).toBe('Too many sign-in attempts.');
    expect($(wrapper, 'login-passkey-error-wait').text()).toBe('Try again in 90 s.');
    expect($(wrapper, 'login-passkey').attributes('disabled')).toBeDefined();
    expect(wa.calls).toEqual([]);

    const busy = pkReceiver({
      [`${A}/auth/passkey/login/finish`]: () =>
        new Response(JSON.stringify(adrError('unavailable', 'busy')), { status: 503, headers: { 'Content-Type': 'application/json', 'Retry-After': '5' } }),
    });
    const second = await mountWithPasskeys(busy.fetch, '/', fakeWebAuthn().browser);
    await click(second.wrapper, 'login-passkey');
    expect($(second.wrapper, 'login-passkey-error').text()).toContain('busy right now (503)');
  });

  it('a browser without passkeys: a note instead of the button, and the password button is primary', async () => {
    const { wrapper } = await mountWithPasskeys(pkReceiver().fetch, '/', fakeWebAuthn(false).browser);
    expect($(wrapper, 'login-passkey').exists()).toBe(false);
    expect($(wrapper, 'login-passkey-unsupported').text()).toContain('This browser can’t use passkeys.');
    expect($(wrapper, 'login-submit').classes()).toContain('primary');
  });

  it('leaving the screen aborts an open prompt', async () => {
    const wa = fakeWebAuthn();
    const held = wa.hold();
    const { wrapper, router } = await mountWithPasskeys(pkReceiver().fetch, '/', wa.browser);
    await click(wrapper, 'login-passkey');
    expect(wa.calls[0]!.signal?.aborted).toBe(false);
    await router.push('/register');
    await settle();
    expect(held.aborted).toBe(true);
  });

  it('no passkey UI on a cloud without passkeys, nor on the relay', async () => {
    const cloud = await mountWithPasskeys(receiver('cloud').fetch, '/', fakeWebAuthn().browser);
    expect($(cloud.wrapper, 'login-passkey').exists()).toBe(false);
    expect(cloud.wrapper.find('.or').exists()).toBe(false);
    expect($(cloud.wrapper, 'login-submit').classes()).toContain('primary');
    const relay = await mountWithPasskeys(
      receiver('relay', { '/api/v1/server': { kind: 'relay', login: 'admin_token', api_version: 1, passkeys: true } }).fetch,
      '/',
      fakeWebAuthn().browser,
    );
    expect($(relay.wrapper, 'login-token').exists()).toBe(true);
    expect($(relay.wrapper, 'login-passkey').exists()).toBe(false);
    expect(relay.wrapper.find('fieldset').exists()).toBe(false);
  });
});

/* ═════════════════ A2 · Create account ═════════════════ */

describe('A2 passkey-first sign-up', () => {
  it('asks only for the email and the Terms, posts method passkey, and says the link creates the passkey', async () => {
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/register', fakeWebAuthn().browser);
    expect($(wrapper, 'register-password').exists()).toBe(false);
    expect($(wrapper, 'register-submit').text()).toBe('Continue with passkey');
    expect($(wrapper, 'signup-steps').text()).toContain('Email link');
    expect($(wrapper, 'register-switch').text()).toBe('Use a password instead');

    await fill(wrapper, { 'register-email': ' sam@example.com ' });
    await submit(wrapper);
    expect(callsTo(server.fetch, `${A}/auth/register`)).toEqual([]);
    expect($(wrapper, 'register-terms-error').exists()).toBe(true);

    await $(wrapper, 'register-terms').setValue(true);
    await submit(wrapper);
    expect(bodyOf(server.fetch, `${A}/auth/register`)).toEqual({ email: 'sam@example.com', method: 'passkey' });
    expect($(wrapper, 'register-sent-text').text()).toContain('to create your passkey and sign in');
    expect($(wrapper, 'register-sent').text()).toContain('Open it on the device that should hold your passkey.');
  });

  it('the sent screen names the address and method that were sent, even if edited while the POST ran', async () => {
    let answer: (r: Response) => void = () => {};
    const server = pkReceiver({ [`${A}/auth/register`]: () => new Promise<Response>((r) => (answer = r)) });
    const { wrapper } = await mountWithPasskeys(server.fetch, '/register', fakeWebAuthn().browser);
    await fill(wrapper, { 'register-email': 'sam@example.com' });
    await $(wrapper, 'register-terms').setValue(true);
    await submit(wrapper);
    await fill(wrapper, { 'register-email': 'other@example.com' });
    if ($(wrapper, 'register-switch').exists()) await click(wrapper, 'register-switch');
    answer(json({ status: 'verification_sent' }, 202));
    await vi.waitFor(() => expect($(wrapper, 'register-sent').exists()).toBe(true));
    expect($(wrapper, 'register-sent-to').text()).toBe('sam@example.com');
    expect($(wrapper, 'register-sent-text').text()).toContain('to create your passkey and sign in');
  });

  it('"Use a password instead" switches to the password form and back', async () => {
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/register', fakeWebAuthn().browser);
    await click(wrapper, 'register-switch');
    expect($(wrapper, 'register-switch').text()).toBe('Use a passkey instead');
    await fill(wrapper, { 'register-email': 'sam@example.com', 'register-password': PASSWORD });
    await $(wrapper, 'register-terms').setValue(true);
    await submit(wrapper);
    expect(bodyOf(server.fetch, `${A}/auth/register`)).toEqual({ email: 'sam@example.com', password: PASSWORD });
    expect($(wrapper, 'register-sent-text').text()).toContain('confirm with the password you just chose');
    expect($(wrapper, 'signup-steps').exists()).toBe(false);
  });

  it.each([
    ['passkeys without passwordless sign-up', pkReceiver({}, false), true],
    ['a browser without passkeys', pkReceiver(), false],
    ['a cloud without passkeys', receiver('cloud'), true],
  ])('%s: the password form only', async (_name, server, browserCan) => {
    const { wrapper } = await mountWithPasskeys(server.fetch, '/register', fakeWebAuthn(browserCan).browser);
    expect($(wrapper, 'register-password').exists()).toBe(true);
    expect($(wrapper, 'register-switch').exists()).toBe(false);
    expect($(wrapper, 'register-submit').text()).toBe('Create account');
  });

  it('an invitation link prefills the address and explains why to keep it', async () => {
    const { wrapper } = await mountWithPasskeys(pkReceiver().fetch, '/register?email=friend%40example.com', fakeWebAuthn().browser);
    expect(wrapper.find<HTMLInputElement>('[data-testid="register-email"]').element.value).toBe('friend@example.com');
    expect($(wrapper, 'register-invite-note').text()).toContain('the invitation waits for exactly this address');
  });
});

/* ═════════════════ A3 · Confirm email ═════════════════ */

describe('A3 confirm the email by creating the first passkey', () => {
  it('/verify-email with mode=passkey: masked token, optional name, then signed in', async () => {
    const server = pkReceiver();
    const wa = fakeWebAuthn();
    const { wrapper, router } = await mountWithPasskeys(server.fetch, `/verify-email?token=${V_TOKEN}&mode=passkey`, wa.browser);
    await settle();
    expect(router.currentRoute.value.query.token).toBeUndefined();
    expect($(wrapper, 'verify-link-token').text()).toContain('za_v_••••3f9a');
    expect($(wrapper, 'verify-email').exists()).toBe(false);
    expect($(wrapper, 'verify-password').exists()).toBe(false);
    expect($(wrapper, 'verify-label').attributes('placeholder')).toBe('e.g. MacBook Pro or YubiKey');
    expect($(wrapper, 'verify-submit').text()).toBe('Create passkey & sign in');

    await fill(wrapper, { 'verify-label': ' iPhone 16 ' });
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
    expect($(wrapper, 'welcome').text()).toBe('Email confirmed and passkey created. You’re signed in.');
    expect(bodyOf(server.fetch, `${A}/auth/verify-email/passkey/begin`)).toEqual({ token: V_TOKEN });
    expect(bodyOf(server.fetch, `${A}/auth/verify-email/passkey/finish`)).toEqual({ challenge_id: 'verify', label: 'iPhone 16', response: REG_CREDENTIAL });
    expect(wa.calls.map((c) => c.kind)).toEqual(['create']);
  });

  it('a /me that fails once after the finish still signs in, without offering the spent link again', async () => {
    let failures = 1;
    const server = pkReceiver({
      '/api/v1/me': () =>
        !server.state.loggedIn ? unauthorized() : failures-- > 0 ? Promise.reject(new TypeError('Failed to fetch')) : json(adrCloudMe()),
    });
    const { wrapper } = await mountWithPasskeys(server.fetch, `/verify?token=${V_TOKEN}&mode=passkey`, fakeWebAuthn().browser);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'verify').exists()).toBe(false));
    expect($(wrapper, 'verify-error').exists()).toBe(false);
    expect($(wrapper, 'boot-retry').exists()).toBe(false);
    expect(callsTo(server.fetch, `${A}/auth/verify-email/passkey/finish`)).toHaveLength(1);
  });

  it('a cancelled prompt keeps the link usable; trying again works', async () => {
    const server = pkReceiver();
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const { wrapper } = await mountWithPasskeys(server.fetch, `/verify?token=${V_TOKEN}&mode=passkey`, wa.browser);
    await submit(wrapper);
    expect($(wrapper, 'verify-error-cancelled').text()).toContain('No passkey was created.');
    expect(callsTo(server.fetch, `${A}/auth/verify-email/passkey/finish`)).toEqual([]);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
  });

  it('a dead link says so with "Get a new link"; a duplicate authenticator asks for another one', async () => {
    const dead = pkReceiver({ [`${A}/auth/verify-email/passkey/begin`]: err(401, 'unauthorized') });
    const { wrapper } = await mountWithPasskeys(dead.fetch, `/verify?token=${V_TOKEN}&mode=passkey`, fakeWebAuthn().browser);
    await submit(wrapper);
    expect($(wrapper, 'verify-error').text()).toBe(VERIFY_LINK_DEAD);
    expect($(wrapper, 'verify-error-link').text()).toBe('Get a new link');

    const wa = fakeWebAuthn();
    wa.fail('duplicate');
    const dup = await mountWithPasskeys(pkReceiver().fetch, `/verify?token=${V_TOKEN}&mode=passkey`, wa.browser);
    await submit(dup.wrapper);
    expect($(dup.wrapper, 'verify-error').text()).toContain('already holds a passkey');
  });

  it('a too long name is refused before any prompt', async () => {
    const wa = fakeWebAuthn();
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, `/verify?token=${V_TOKEN}&mode=passkey`, wa.browser);
    await wrapper.find<HTMLInputElement>('[data-testid="verify-label"]').setValue('x'.repeat(65));
    await submit(wrapper);
    expect($(wrapper, 'verify-label-error').text()).toContain('64');
    expect(wa.calls).toEqual([]);
  });

  it('64 emoji are a valid name: no maxlength that counts UTF-16 units cuts them', async () => {
    const wa = fakeWebAuthn();
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, `/verify?token=${V_TOKEN}&mode=passkey`, wa.browser);
    expect($(wrapper, 'verify-label').attributes('maxlength')).toBeUndefined();
    const name = '🔑'.repeat(64);
    await wrapper.find<HTMLInputElement>('[data-testid="verify-label"]').setValue(name);
    await submit(wrapper);
    expect($(wrapper, 'verify-label-error').exists()).toBe(false);
    await vi.waitFor(() => expect(callsTo(server.fetch, `${A}/auth/verify-email/passkey/finish`)).toHaveLength(1));
    expect(bodyOf(server.fetch, `${A}/auth/verify-email/passkey/finish`)).toMatchObject({ label: name });
  });

  it('no token: a pasted link names its mode, and a link below switches between the two', async () => {
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/verify-email', fakeWebAuthn().browser);
    expect($(wrapper, 'verify-email').exists()).toBe(true);
    await fill(wrapper, { 'verify-token': `https://zeroaggro.test/#/verify-email?token=${V_TOKEN}&mode=passkey` });
    expect($(wrapper, 'verify-email').exists()).toBe(false);
    expect($(wrapper, 'verify-label').exists()).toBe(true);
    await click(wrapper, 'verify-use-password');
    expect($(wrapper, 'verify-password').exists()).toBe(true);
    await click(wrapper, 'verify-use-passkey');
    expect($(wrapper, 'verify-label').exists()).toBe(true);
    await submit(wrapper);
    expect(bodyOf(server.fetch, `${A}/auth/verify-email/passkey/begin`)).toEqual({ token: V_TOKEN });
  });

  it('a cloud without passkeys ignores mode=passkey and keeps the password confirmation', async () => {
    const { wrapper } = await mountWithPasskeys(receiver('cloud').fetch, `/verify?token=${V_TOKEN}&mode=passkey`, fakeWebAuthn().browser);
    expect($(wrapper, 'verify-email').exists()).toBe(true);
    expect($(wrapper, 'verify-label').exists()).toBe(false);
    expect($(wrapper, 'verify-use-passkey').exists()).toBe(false);
  });
});

/* ═════════════════ A4 · Recover account ═════════════════ */

describe('A4 recover the account', () => {
  it('the request screen says "Recover your account" and names both ways', async () => {
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, '/forgot-password', fakeWebAuthn().browser);
    expect(wrapper.find('h1').text()).toBe('Recover your account');
    expect($(wrapper, 'forgot-lead').text()).toContain('Forgot your password or lost your passkey?');
    expect($(wrapper, 'forgot-submit').text()).toBe('Send recovery link');
    await fill(wrapper, { 'forgot-email': 'a@example.com' });
    await submit(wrapper);
    expect($(wrapper, 'forgot-sent').text()).toContain('create a new passkey or set a new password');
  });

  it.each([
    [false, 'Passkey created. Every other device was signed out.'],
    [true, 'Passkey created and older passkeys revoked. Every other device was signed out.'],
  ])('a new passkey (revoke others: %s) signs this browser in', async (revoke, welcome) => {
    const server = pkReceiver();
    const { wrapper, router } = await mountWithPasskeys(server.fetch, `/reset-password?token=${R_TOKEN}`, fakeWebAuthn().browser);
    await settle();
    expect(router.currentRoute.value.query.token).toBeUndefined();
    expect($(wrapper, 'reset-link-token').text()).toContain('za_r_••••91c2');
    expect($(wrapper, 'reset-tab-passkey').attributes('aria-selected')).toBe('true');
    if (revoke) {
      await $(wrapper, 'reset-revoke').setValue(true);
      expect($(wrapper, 'reset-revoke-warning').text()).toContain('Only the new passkey will work.');
      expect($(wrapper, 'reset-submit').text()).toBe('Create passkey and revoke the others');
    }
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
    expect($(wrapper, 'welcome').text()).toBe(welcome);
    expect(bodyOf(server.fetch, `${A}/auth/recover/passkey/begin`)).toEqual({ token: R_TOKEN, revoke_existing_passkeys: revoke });
    expect(bodyOf(server.fetch, `${A}/auth/recover/passkey/finish`)).toEqual({ challenge_id: 'recover', response: REG_CREDENTIAL });
    expect(callsTo(server.fetch, `${A}/auth/reset-password`)).toEqual([]);
  });

  it('a /me that fails after the finish never offers the spent link again: the retry screen, then the dashboard', async () => {
    let offline = true;
    const server = pkReceiver({
      '/api/v1/me': () =>
        !server.state.loggedIn ? unauthorized() : offline ? Promise.reject(new TypeError('Failed to fetch')) : json(adrCloudMe()),
    });
    const { wrapper } = await mountWithPasskeys(server.fetch, `/reset-password?token=${R_TOKEN}`, fakeWebAuthn().browser);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'boot-retry').exists()).toBe(true));
    expect($(wrapper, 'reset-submit').exists()).toBe(false);
    offline = false;
    await click(wrapper, 'boot-retry');
    await vi.waitFor(() => expect($(wrapper, 'boot-retry').exists()).toBe(false));
    expect($(wrapper, 'reset-password').exists()).toBe(false);
    expect(callsTo(server.fetch, `${A}/auth/recover/passkey/finish`)).toHaveLength(1);
  });

  it('the password tab keeps the reset form, which ends every session', async () => {
    const server = pkReceiver();
    const wa = fakeWebAuthn();
    const { wrapper } = await mountWithPasskeys(server.fetch, `/reset-password?token=${R_TOKEN}`, wa.browser);
    await click(wrapper, 'reset-tab-password');
    expect($(wrapper, 'reset-tab-password').attributes('aria-selected')).toBe('true');
    expect(wrapper.text()).toContain('Your passkeys keep working');
    await fill(wrapper, { 'reset-password-input': PASSWORD });
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'login-notice').exists()).toBe(true));
    expect(bodyOf(server.fetch, `${A}/auth/reset-password`)).toEqual({ token: R_TOKEN, password: PASSWORD });
    expect(wa.calls).toEqual([]);
  });

  it('arrow keys move between the tabs', async () => {
    const { wrapper } = await mountWithPasskeys(pkReceiver().fetch, `/reset-password?token=${R_TOKEN}`, fakeWebAuthn().browser);
    ($(wrapper, 'reset-tab-passkey').element as HTMLElement).focus();
    await wrapper.find('[role="tablist"]').trigger('keydown', { key: 'ArrowRight' });
    await settle();
    expect($(wrapper, 'reset-tab-password').attributes('aria-selected')).toBe('true');
    expect($(wrapper, 'reset-tab-password').attributes('tabindex')).toBe('0');
    expect(document.activeElement).toBe($(wrapper, 'reset-tab-password').element);
    await wrapper.find('[role="tablist"]').trigger('keydown', { key: 'ArrowLeft' });
    await settle();
    expect(document.activeElement).toBe($(wrapper, 'reset-tab-passkey').element);
  });

  it('a refused link shows the dead-link screen; the passkey limit asks to revoke the others', async () => {
    const dead = pkReceiver({ [`${A}/auth/recover/passkey/begin`]: err(401, 'unauthorized') });
    const { wrapper } = await mountWithPasskeys(dead.fetch, `/reset-password?token=${R_TOKEN}`, fakeWebAuthn().browser);
    await submit(wrapper);
    expect($(wrapper, 'reset-invalid').text()).toContain(RECOVER_LINK_DEAD.split('. ')[1]!.slice(0, 20));
    expect($(wrapper, 'reset-new-link').exists()).toBe(true);

    const full = pkReceiver({ [`${A}/auth/recover/passkey/finish`]: err(409, 'conflict') });
    const second = await mountWithPasskeys(full.fetch, `/reset-password?token=${R_TOKEN}`, fakeWebAuthn().browser);
    await submit(second.wrapper);
    expect($(second.wrapper, 'reset-error').text()).toContain('Revoke all existing passkeys');
  });

  it('a cancelled prompt changes nothing and keeps the link', async () => {
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const server = pkReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, `/reset-password?token=${R_TOKEN}`, wa.browser);
    await submit(wrapper);
    expect($(wrapper, 'reset-error-cancelled').text()).toContain('Nothing changed and your link still works');
    expect(callsTo(server.fetch, `${A}/auth/recover/passkey/finish`)).toEqual([]);
  });

  it('a cloud without passkeys keeps the plain reset form', async () => {
    const { wrapper } = await mountWithPasskeys(receiver('cloud').fetch, `/reset-password?token=${R_TOKEN}`, fakeWebAuthn().browser);
    expect(wrapper.find('h1').text()).toBe('Set a new password');
    expect($(wrapper, 'reset-tab-passkey').exists()).toBe(false);
  });
});

/* ═════════════════ D · Account ═════════════════ */

const MAC = () => wirePasskey();
const PIXEL = () => wirePasskey({ id: 'pk-pixel', label: 'Pixel 9', current: false, last_used_at: '2026-12-01T08:00:00Z' });
const YUBI = () => wirePasskey({ id: 'pk-yubi', label: 'YubiKey 5C', icon: 'key', current: false, last_used_at: null, clone_warning: true });

/** A signed-in cloud with passkeys, its account's factors and passkey routes. */
function accountCloud(o: { hasPassword: boolean; keys: ReturnType<typeof wirePasskey>[]; passwordless?: boolean; routes?: Record<string, Route> }) {
  const state = { hasPassword: o.hasPassword, keys: [...o.keys], loggedIn: true };
  const one: Record<string, Route> = {};
  for (const k of o.keys) {
    one[`${A}/account/passkeys/${k.id}`] = (_u: string, init?: RequestInit) => {
      const i = state.keys.findIndex((x) => x.id === k.id);
      if (init?.method === 'DELETE') {
        const [gone] = state.keys.splice(i, 1);
        if (gone!.current) state.loggedIn = false;
        return json({ signed_out: !!gone!.current });
      }
      state.keys[i] = { ...state.keys[i]!, label: JSON.parse(String(init?.body)).label };
      return json({ passkey: state.keys[i] });
    };
  }
  const server = fakeServer({
    ...signedIn('cloud'),
    '/api/v1/server': passkeyServerInfo(o.passwordless ?? true),
    '/api/v1/me': (_u: string, init?: RequestInit) =>
      init?.method === 'DELETE' ? noContent() : state.loggedIn ? json(meWith(state.hasPassword, state.keys.length)) : unauthorized(),
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': () => json({ issues: [] }),
    '/api/v1/projects/home/sources': adrSources(),
    '/api/v1/me/deletion': adrDeletionPreview(),
    [`${A}/account/passkeys`]: () => (state.loggedIn ? json({ passkeys: state.keys }) : unauthorized()),
    [`${A}/account/reauth/passkey/begin`]: requestBegin('reauth'),
    [`${A}/account/passkeys/add/begin`]: creationBegin('add'),
    [`${A}/account/passkeys/add/finish`]: () => {
      const p = wirePasskey({ id: 'pk-new', label: 'iPhone 16', current: false, last_used_at: null });
      state.keys.push(p);
      return json({ passkey: p }, 201);
    },
    [`${A}/auth/password/set`]: () => {
      state.hasPassword = true;
      return json({ user: { id: 'u1' } });
    },
    [`${A}/auth/password`]: () => {
      state.hasPassword = false;
      return json({ status: 'ok' });
    },
    ...one,
    ...o.routes,
  });
  return { ...server, state };
}

async function openAccount(server: { fetch: Parameters<typeof mountWithPasskeys>[0] }, wa = fakeWebAuthn()) {
  const m = await mountWithPasskeys(server.fetch, '/account', wa.browser);
  await vi.waitFor(() => expect($(m.wrapper, 'pk-list').exists() || $(m.wrapper, 'pk-empty').exists()).toBe(true));
  return { ...m, wa };
}

const rows = (w: VueWrapper) => w.findAll('[data-testid="pk-row"]');
const deleteCalls = (fetch: { mock: { calls: unknown[][] } }) =>
  fetch.mock.calls.filter((c) => String(c[0]) === '/api/v1/me' && (c[1] as RequestInit | undefined)?.method === 'DELETE');

describe('D Passkeys card', () => {
  it('lists the passkeys between Profile and Password, with icons, dates and badges', async () => {
    const { wrapper } = await openAccount(accountCloud({ hasPassword: true, keys: [MAC(), PIXEL(), YUBI()] }));
    const cards = wrapper.findAll('.acct > section').map((s) => s.attributes('data-testid'));
    expect(cards.slice(0, 3)).toEqual(['profile', 'passkeys-card', 'password-card']);
    expect($(wrapper, 'pk-count').text()).toBe('3 enrolled');
    expect(rows(wrapper).map((r) => r.find('[data-testid="pk-label"]').text())).toEqual(['MacBook Pro', 'Pixel 9', 'YubiKey 5C']);
    expect(rows(wrapper)[0]!.find('[data-testid="pk-current"]').text()).toBe('This session');
    expect(rows(wrapper)[0]!.find('[data-testid="pk-meta"]').text()).toMatch(/^Added 3 Mar 2026 · Last used /);
    expect(rows(wrapper)[2]!.find('[data-testid="pk-meta"]').text()).toContain('Not used yet');
    expect(rows(wrapper)[2]!.find('[data-testid="pk-clone"]').exists()).toBe(true);
    expect(rows(wrapper)[2]!.find('.proj-av').attributes('title')).toBe('Security key');
    expect($(wrapper, 'export-passkeys').text()).toBe('Passkey names and dates, never the keys');
    expect($(wrapper, 'pk-guard').exists()).toBe(false);
  });

  it('renames in the row: PATCH with the trimmed name; a blank name is refused', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC(), PIXEL()] });
    const { wrapper } = await openAccount(server);
    await rows(wrapper)[1]!.find('[data-testid="pk-rename"]').trigger('click');
    await settle();
    await fill(wrapper, { 'pk-rename-input': '   ' });
    await click(wrapper, 'pk-rename-save');
    expect($(wrapper, 'pk-rename-error').text()).toBe('Enter a name.');
    expect(callsTo(server.fetch, `${A}/account/passkeys/pk-pixel`)).toEqual([]);
    await fill(wrapper, { 'pk-rename-input': ' Work phone ' });
    await $(wrapper, 'pk-rename-input').trigger('keydown', { key: 'Enter' });
    await vi.waitFor(() => expect(rows(wrapper)[1]!.find('[data-testid="pk-label"]').exists()).toBe(true));
    expect(bodyOf(server.fetch, `${A}/account/passkeys/pk-pixel`)).toEqual({ label: 'Work phone' });
    await vi.waitFor(() => expect(rows(wrapper)[1]!.find('[data-testid="pk-label"]').text()).toBe('Work phone'));
  });

  it('revokes another passkey after the confirm dialog, and refreshes the list', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC(), PIXEL()] });
    const { wrapper } = await openAccount(server);
    await rows(wrapper)[1]!.find('[data-testid="pk-revoke"]').trigger('click');
    await settle();
    const dialog = $(wrapper, 'pk-revoke-dialog');
    expect(dialog.attributes('role')).toBe('dialog');
    expect(dialog.text()).toContain('Revoke “Pixel 9”?');
    expect(dialog.text()).toContain('You keep 1 other passkey and your password.');
    expect(dialog.text()).toContain('Remove it there too.');
    await click(wrapper, 'pk-revoke-confirm');
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(1));
    expect($(wrapper, 'pk-revoke-dialog').exists()).toBe(false);
    expect(callsTo(server.fetch, `${A}/account/passkeys/pk-pixel`)[0]!.init.method).toBe('DELETE');
  });

  it('revoking this session’s passkey warns, then signs this browser out with a notice', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC(), PIXEL()] });
    const { wrapper } = await openAccount(server);
    await rows(wrapper)[0]!.find('[data-testid="pk-revoke"]').trigger('click');
    await settle();
    expect($(wrapper, 'pk-revoke-current').text()).toContain('You signed in with this passkey.');
    expect($(wrapper, 'pk-revoke-confirm').text()).toBe('Revoke and sign out');
    await click(wrapper, 'pk-revoke-confirm');
    await vi.waitFor(() => expect($(wrapper, 'login-notice').exists()).toBe(true));
    expect($(wrapper, 'login-notice').text()).toContain('Passkey revoked.');
  });

  it('a 409 from the server (last factor, raced) shows in the dialog', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC(), PIXEL()], routes: { [`${A}/account/passkeys/pk-pixel`]: err(409, 'conflict') } });
    const { wrapper } = await openAccount(server);
    await rows(wrapper)[1]!.find('[data-testid="pk-revoke"]').trigger('click');
    await settle();
    await click(wrapper, 'pk-revoke-confirm');
    expect($(wrapper, 'pk-revoke-error').text()).toContain('This is your only way to sign in.');
    expect($(wrapper, 'pk-revoke-dialog').exists()).toBe(true);
  });

  it('last-factor guard: the only passkey of a passkey-only account cannot be revoked, and says why', async () => {
    const { wrapper } = await openAccount(accountCloud({ hasPassword: false, keys: [MAC()] }));
    const revoke = $(wrapper, 'pk-revoke');
    expect(revoke.attributes('aria-disabled')).toBe('true');
    expect(revoke.attributes('disabled')).toBeUndefined();
    expect(revoke.attributes('aria-describedby')).toBe('pk-guard');
    expect($(wrapper, 'pk-guard').attributes('id')).toBe('pk-guard');
    expect($(wrapper, 'pk-guard').text()).toContain('Add another passkey or set a password before removing your last passkey.');
    await click(wrapper, 'pk-revoke');
    expect($(wrapper, 'pk-revoke-dialog').exists()).toBe(false);
  });

  it('adds a passkey after confirming with a passkey (two prompts), then highlights it', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC()] });
    const { wrapper, wa } = await openAccount(server);
    await click(wrapper, 'pk-add-open');
    expect($(wrapper, 'pk-add-with-passkey').attributes('aria-checked')).toBe('true');
    expect($(wrapper, 'pk-add-help').text()).toContain('asks twice');
    await fill(wrapper, { 'pk-add-label': 'iPhone 16' });
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await vi.waitFor(() => expect($(wrapper, 'pk-added').exists()).toBe(true));
    expect($(wrapper, 'pk-added').text()).toContain('“iPhone 16” can sign in right away. We mailed a security notice to a@example.com.');
    expect(wa.calls.map((c) => c.kind)).toEqual(['get', 'create']);
    expect(bodyOf(server.fetch, `${A}/account/passkeys/add/begin`)).toEqual({ passkey: { challenge_id: 'reauth', response: AUTH_CREDENTIAL } });
    expect(bodyOf(server.fetch, `${A}/account/passkeys/add/finish`)).toEqual({ challenge_id: 'add', label: 'iPhone 16', response: REG_CREDENTIAL });
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2));
    expect(rows(wrapper)[1]!.classes()).toContain('hl');
  });

  it('a 401 of the add finish with a live session (confirmation gone stale) keeps this browser signed in', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC()], routes: { [`${A}/account/passkeys/add/finish`]: unauthorized } });
    const { wrapper } = await openAccount(server);
    await click(wrapper, 'pk-add-open');
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await vi.waitFor(() => expect($(wrapper, 'pk-add-error').exists()).toBe(true));
    expect($(wrapper, 'pk-add-error').text()).toContain('This confirmation expired or no longer works. Try again.');
    expect($(wrapper, 'pk-list').exists()).toBe(true);
    expect($(wrapper, 'login-notice').exists()).toBe(false);
  });

  it('a 401 of the add finish with a dead session drops to sign-in', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC()], routes: { [`${A}/account/passkeys/add/finish`]: () => {
      server.state.loggedIn = false;
      return unauthorized();
    } } });
    const { wrapper } = await openAccount(server);
    await click(wrapper, 'pk-add-open');
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await vi.waitFor(() => expect($(wrapper, 'login-notice').text()).toBe('Your session ended. Sign in again.'));
  });

  it('adds a passkey with the password; a wrong password shows under the field and clears it', async () => {
    let refuse = true;
    const server = accountCloud({
      hasPassword: true,
      keys: [MAC()],
      routes: {
        [`${A}/account/passkeys/add/begin`]: () => (refuse ? json(adrError('bad_request', 'wrong', 'current_password'), 400) : json(creationBegin('add'))),
      },
    });
    const { wrapper, wa } = await openAccount(server);
    await click(wrapper, 'pk-add-open');
    await click(wrapper, 'pk-add-with-password');
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await settle();
    expect($(wrapper, 'pk-add-password-error').text()).toBe('Enter your password.');
    expect(callsTo(server.fetch, `${A}/account/passkeys/add/begin`)).toEqual([]);
    await fill(wrapper, { 'pk-add-password': 'wrong one' });
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await settle();
    expect($(wrapper, 'pk-add-password-error').text()).toBe('Password not accepted.');
    expect(wrapper.find<HTMLInputElement>('[data-testid="pk-add-password"]').element.value).toBe('');
    refuse = false;
    await fill(wrapper, { 'pk-add-password': PASSWORD });
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await vi.waitFor(() => expect($(wrapper, 'pk-added').exists()).toBe(true));
    expect(bodyOf(server.fetch, `${A}/account/passkeys/add/begin`, 1)).toEqual({ current_password: PASSWORD });
    expect(wa.calls.map((c) => c.kind)).toEqual(['create']);
  });

  it('a cancelled prompt while adding is a calm note and keeps the form', async () => {
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const { wrapper } = await openAccount(accountCloud({ hasPassword: false, keys: [MAC()] }), wa);
    await click(wrapper, 'pk-add-open');
    expect($(wrapper, 'pk-add-with-password').exists()).toBe(false);
    await wrapper.find('[data-testid="pk-addbox"]').trigger('submit');
    await settle();
    expect($(wrapper, 'pk-add-error-cancelled').text()).toContain('No passkey was added.');
    expect($(wrapper, 'pk-addbox').exists()).toBe(true);
  });

  it('password-only account: the empty state, and Remove password disabled until a passkey exists', async () => {
    const { wrapper } = await openAccount(accountCloud({ hasPassword: true, keys: [] }));
    expect($(wrapper, 'pk-empty').text()).toContain('No passkeys yet');
    const remove = $(wrapper, 'pw-remove');
    expect(remove.attributes('aria-disabled')).toBe('true');
    expect(remove.attributes('aria-describedby')).toBe('pw-guard');
    expect($(wrapper, 'pw-guard').text()).toBe('Your password is your only way to sign in. Add a passkey before you can remove it.');
    await click(wrapper, 'pw-remove');
    expect($(wrapper, 'pw-remove-dialog').exists()).toBe(false);
  });

  it('without passwordless sign-up there is no Remove password at all', async () => {
    const { wrapper } = await openAccount(accountCloud({ hasPassword: true, keys: [MAC()], passwordless: false }));
    expect($(wrapper, 'pw-open').exists()).toBe(true);
    expect($(wrapper, 'pw-remove').exists()).toBe(false);
  });

  it('a cloud without passkeys shows neither the card nor the export line', async () => {
    const server = fakeServer({ ...signedIn('cloud'), '/api/v1/projects': adrProjects(), '/api/v1/projects/home/issues': () => json({ issues: [] }), '/api/v1/projects/home/sources': adrSources() });
    const { wrapper } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect($(wrapper, 'account').exists()).toBe(true));
    expect($(wrapper, 'passkeys-card').exists()).toBe(false);
    expect($(wrapper, 'export-passkeys').exists()).toBe(false);
    expect($(wrapper, 'pw-remove').exists()).toBe(false);
    expect(server.urls().some((u) => u.includes('/account/passkeys'))).toBe(false);
  });
});

describe('D Password card with passkeys', () => {
  it('passkey-only: "Not set", then adds a password confirmed with a passkey', async () => {
    const server = accountCloud({ hasPassword: false, keys: [MAC(), YUBI()] });
    const { wrapper, wa } = await openAccount(server);
    expect($(wrapper, 'pw-not-set').text()).toBe('Not set');
    expect($(wrapper, 'pw-open').exists()).toBe(false);
    await click(wrapper, 'pw-add-open');
    expect($(wrapper, 'password-card').text()).toContain('Saving it signs out every other device; this one stays signed in.');
    await fill(wrapper, { 'pw-add-new': 'short' });
    await wrapper.find('[data-testid="password-card"] form').trigger('submit');
    await settle();
    expect($(wrapper, 'pw-add-new-error').exists()).toBe(true);
    expect(wa.calls).toEqual([]);
    await fill(wrapper, { 'pw-add-new': PASSWORD });
    await wrapper.find('[data-testid="password-card"] form').trigger('submit');
    await vi.waitFor(() => expect($(wrapper, 'pw-added').exists()).toBe(true));
    expect($(wrapper, 'pw-added').text()).toContain('Other devices were signed out.');
    expect(bodyOf(server.fetch, `${A}/auth/password/set`)).toEqual({ new_password: PASSWORD, passkey: { challenge_id: 'reauth', response: AUTH_CREDENTIAL } });
    await vi.waitFor(() => expect($(wrapper, 'pw-not-set').exists()).toBe(false));
    expect($(wrapper, 'pw-open').exists()).toBe(true);
  });

  it('hybrid: Remove password asks first, confirms with a passkey, then shows "Not set"', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC(), PIXEL()] });
    const { wrapper } = await openAccount(server);
    await click(wrapper, 'pw-remove');
    expect($(wrapper, 'pw-remove-dialog').text()).toContain('You keep signing in with your 2 passkeys');
    expect($(wrapper, 'pw-remove-dialog').text()).toContain('Every other device is signed out; this one stays signed in.');
    await click(wrapper, 'pw-remove-confirm');
    await vi.waitFor(() => expect($(wrapper, 'pw-removed').exists()).toBe(true));
    expect(callsTo(server.fetch, `${A}/auth/password`)[0]!.init.method).toBe('DELETE');
    expect(bodyOf(server.fetch, `${A}/auth/password`)).toEqual({ passkey: { challenge_id: 'reauth', response: AUTH_CREDENTIAL } });
    await vi.waitFor(() => expect($(wrapper, 'pw-not-set').exists()).toBe(true));
  });

  it('remove refused by the rollout gate (403) says so in the dialog', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC()], routes: { [`${A}/auth/password`]: err(403, 'forbidden') } });
    const { wrapper } = await openAccount(server);
    await click(wrapper, 'pw-remove');
    await click(wrapper, 'pw-remove-confirm');
    expect($(wrapper, 'pw-remove-error').text()).toBe('This server doesn’t allow removing the password yet.');
  });
});

describe('D Delete account with passkeys', () => {
  async function openDelete(server: ReturnType<typeof accountCloud>, wa = fakeWebAuthn()) {
    const m = await openAccount(server, wa);
    await click(m.wrapper, 'delete');
    await vi.waitFor(() => expect($(m.wrapper, 'del-email').exists()).toBe(true));
    return m;
  }

  it('passkey-only: no password field; confirms with a passkey and sends the proof', async () => {
    const server = accountCloud({ hasPassword: false, keys: [MAC()] });
    const { wrapper, wa } = await openDelete(server);
    expect($(wrapper, 'del-password').exists()).toBe(false);
    expect($(wrapper, 'del-with-passkey').exists()).toBe(false);
    expect($(wrapper, 'del-sessions').text()).toContain('All your sessions, passkeys and remembered devices');
    expect($(wrapper, 'del-submit').attributes('disabled')).toBeDefined();
    await fill(wrapper, { 'del-email': 'a@example.com' });
    expect($(wrapper, 'del-submit').text()).toBe('Confirm with passkey');
    await wrapper.find('.del-form').trigger('submit');
    await vi.waitFor(() => expect(deleteCalls(server.fetch)).toHaveLength(1));
    expect(JSON.parse(String((deleteCalls(server.fetch)[0]![1] as RequestInit).body))).toEqual({
      confirm_email: 'a@example.com',
      delete_shared_project_ids: [],
      passkey: { challenge_id: 'reauth', response: AUTH_CREDENTIAL },
    });
    expect(wa.calls.map((c) => c.kind)).toEqual(['get']);
  });

  it('shared projects: the confirmed IDs go with the proof', async () => {
    const preview = { ...adrDeletionPreview(), shared_projects: [{ id: 'game', name: 'Game Server', other_members: ['alex@example.com'] }] };
    const server = accountCloud({ hasPassword: false, keys: [MAC()], routes: { '/api/v1/me/deletion': () => json(preview) } });
    const { wrapper } = await openDelete(server);
    await fill(wrapper, { 'del-email': 'a@example.com' });
    await $(wrapper, 'del-also-shared').setValue(true);
    await wrapper.find('.del-form').trigger('submit');
    await vi.waitFor(() => expect(deleteCalls(server.fetch)).toHaveLength(1));
    expect(JSON.parse(String((deleteCalls(server.fetch)[0]![1] as RequestInit).body))).toEqual({
      confirm_email: 'a@example.com',
      delete_shared_project_ids: ['game'],
      passkey: { challenge_id: 'reauth', response: AUTH_CREDENTIAL },
    });
  });

  it('projects that change while the prompt is open: no DELETE, the proof is dropped, the list is shown again', async () => {
    let preview = adrDeletionPreview();
    const server = accountCloud({ hasPassword: false, keys: [MAC()], routes: { '/api/v1/me/deletion': () => json(preview) } });
    const wa = fakeWebAuthn();
    const { wrapper } = await openDelete(server, wa);
    await fill(wrapper, { 'del-email': 'a@example.com' });
    const held = wa.hold();
    await wrapper.find('.del-form').trigger('submit');
    await vi.waitFor(() => expect(wa.calls).toHaveLength(1));
    preview = { ...preview, shared_projects: [{ id: 'game', name: 'Game Server', other_members: ['alex@example.com'] }] };
    held.release();
    await settle();
    await vi.waitFor(() => expect(wrapper.text()).toContain('Check the list again.'));
    expect(deleteCalls(server.fetch)).toEqual([]);
  });

  it('a cancelled prompt deletes nothing and says so calmly', async () => {
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const server = accountCloud({ hasPassword: false, keys: [MAC()] });
    const { wrapper } = await openDelete(server, wa);
    await fill(wrapper, { 'del-email': 'a@example.com' });
    await wrapper.find('.del-form').trigger('submit');
    await settle();
    expect($(wrapper, 'del-cancelled').text()).toContain('Nothing was deleted.');
    expect(deleteCalls(server.fetch)).toEqual([]);
  });

  it('hybrid: passkey first, or the password', async () => {
    const server = accountCloud({ hasPassword: true, keys: [MAC()] });
    const { wrapper, wa } = await openDelete(server);
    expect($(wrapper, 'del-with-passkey').attributes('aria-checked')).toBe('true');
    await click(wrapper, 'del-with-password');
    await fill(wrapper, { 'del-email': 'a@example.com', 'del-password': PASSWORD });
    await wrapper.find('.del-form').trigger('submit');
    await vi.waitFor(() => expect(deleteCalls(server.fetch)).toHaveLength(1));
    expect(JSON.parse(String((deleteCalls(server.fetch)[0]![1] as RequestInit).body))).toEqual({
      confirm_email: 'a@example.com',
      delete_shared_project_ids: [],
      current_password: PASSWORD,
    });
    expect(wa.calls).toEqual([]);
  });

  it('password-only: unchanged, no chooser', async () => {
    const { wrapper } = await openDelete(accountCloud({ hasPassword: true, keys: [] }));
    expect($(wrapper, 'del-password').exists()).toBe(true);
    expect($(wrapper, 'del-with-passkey').exists()).toBe(false);
  });
});
