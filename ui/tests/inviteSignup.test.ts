/**
 * Sign-up from an invitation link (#244): `/#/register?email=…&invite=za_i_…` mounted in http
 * mode against a fake cloud (cloud/internal/api/invite_signup.go) with a fake browser prompt.
 * The token leaves the address bar before the session boots, the server's address shows locked,
 * and both ways sign straight in: no /auth/register call, no "Check your mail".
 */
import { mount, type VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import Root from '../src/Root.vue';
import { buildApi } from '../src/api';
import { createAuthClient } from '../src/api/auth';
import { API_KEY } from '../src/composables/useApi';
import { createAppRouter } from '../src/router';
import { ApiError } from '../src/api/errors';
import { findInviteToken } from '../src/domain/accountForms';
import { describeInviteError, inviteDeadEnd, invitePasskeysRefused } from '../src/domain/invite';
import { adrError, json } from './adrFixtures';
import { bodyOf, callsTo, fill, rateLimited, receiver, submit, unmountAll, type Route } from './authHarness';
import { resetSingletons, settle } from './helpers';
import { creationBegin, fakeWebAuthn, mountWithPasskeys, passkeyServerInfo, REG_CREDENTIAL } from './passkeyHarness';

const A = '/api/v1';
const INSPECT = `${A}/auth/invite/inspect`;
const BEGIN = `${A}/auth/invite/passkey/begin`;
const FINISH = `${A}/auth/invite/passkey/finish`;
const PASSWORD_SIGNUP = `${A}/auth/invite/password`;
const REGISTER = `${A}/auth/register`;
/** Canonical: 32 bytes, so the last character's 2 spare bits are zero (the cloud decodes strictly). */
const I_TOKEN = `za_i_${'I'.repeat(39)}7c2w`;
const I_TOKEN_2 = `za_i_${'J'.repeat(39)}9d3A`;
/** The right length and alphabet, but nonzero spare bits: the cloud's strict decoder refuses it. */
const NONCANONICAL = `za_i_${'I'.repeat(39)}7c2e`;
const PASSWORD = 'correct horse battery staple';
const PASSKEY_WELCOME = 'Account created with your passkey. You’re signed in.';
const PASSWORD_WELCOME = 'Account created. You’re signed in.';

const $ = (w: VueWrapper, id: string) => w.find(`[data-testid="${id}"]`);
const click = async (w: VueWrapper, id: string) => {
  await $(w, id).trigger('click');
  await settle();
};
const err = (status: number, code: string, field?: string) => () => json(adrError(code, 'refused', field), status);
const invalidToken = err(400, 'invalid_request', 'token');
const accountExists = err(409, 'conflict');
const inviteInfo = (kind = 'project', existing = false, email = 'invited@example.com') => ({ email, kind, existing_account: existing });
/** The mail's link: the address (for older dashboards) and the token. */
const link = (token = I_TOKEN, email = 'typed@example.com') => `/register?email=${encodeURIComponent(email)}&invite=${token}`;

/** A logged-out cloud with passkeys and the invite endpoints; both sign-ups set the session. */
function inviteReceiver(routes: Record<string, Route> = {}, passwordless = true) {
  const signIn = () => {
    server.state.loggedIn = true;
    return json({ user: { id: 'u1', email: 'invited@example.com' } });
  };
  const server = receiver('cloud', {
    '/api/v1/server': passkeyServerInfo(passwordless),
    [INSPECT]: inviteInfo(),
    [BEGIN]: creationBegin('invite'),
    [FINISH]: signIn,
    [PASSWORD_SIGNUP]: signIn,
    ...routes,
  });
  return server;
}

const inviteCalls = (fetch: Parameters<typeof callsTo>[0]) =>
  [INSPECT, BEGIN, FINISH, PASSWORD_SIGNUP].flatMap((p) => callsTo(fetch, p));

/**
 * The app as main.ts starts it, in the real (happy-dom) address bar at `/#<path>`: the router on
 * hash history, created after the address is set. `writes` is every URL and state the app wrote
 * to the history since.
 */
function openInBrowser(path: string) {
  window.history.replaceState(null, '', `/#${path}`);
  const written: unknown[] = [];
  const push = vi.spyOn(window.history, 'pushState');
  const replace = vi.spyOn(window.history, 'replaceState');
  for (const spy of [push, replace]) spy.mockImplementation(function (this: History, ...args) {
    written.push(args[0], args[2]);
    return (spy === push ? History.prototype.pushState : History.prototype.replaceState).apply(this, args);
  });
  return {
    writes: () => JSON.stringify(written),
    async mount(fetch: Parameters<typeof buildApi>[0]['fetch']) {
      const ctx = await buildApi({ mode: 'http', fetch, webauthn: fakeWebAuthn().browser });
      const router = createAppRouter();
      const wrapper = mount(Root, { attachTo: document.body, global: { plugins: [router], provide: { [API_KEY as symbol]: ctx } } });
      cleanups.push(() => wrapper.unmount());
      await router.isReady();
      await settle();
      return { wrapper, router };
    },
  };
}
const cleanups: (() => void)[] = [];

beforeEach(resetSingletons);
afterEach(() => {
  unmountAll();
  for (const done of cleanups.splice(0)) done();
  vi.restoreAllMocks();
  window.history.replaceState(null, '', '/');
  vi.useRealTimers();
});

/* ═════════════════ The link ═════════════════ */

describe('the invitation link', () => {
  it('drops the token from the address on mount, inspects it, and shows the server’s address locked', async () => {
    let answer: (r: Response) => void = () => {};
    const server = inviteReceiver({ [INSPECT]: () => new Promise<Response>((r) => (answer = r)) });
    const { wrapper, router } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    expect(router.currentRoute.value.query.invite).toBeUndefined();
    expect(router.currentRoute.value.query.email).toBe('typed@example.com');
    expect($(wrapper, 'invite-inspecting').text()).toContain('Checking your invitation…');
    expect(bodyOf(server.fetch, INSPECT)).toEqual({ token: I_TOKEN });

    answer(json(inviteInfo('project')));
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
    const email = wrapper.find<HTMLInputElement>('[data-testid="invite-email"]');
    // The server's address, never the link's `email`.
    expect(email.element.value).toBe('invited@example.com');
    expect(email.attributes('readonly')).toBeDefined();
    expect(email.attributes('autocomplete')).toBe('username');
    expect($(wrapper, 'invite').text()).toContain('From your invitation — can’t be changed here.');
    expect($(wrapper, 'invite-note').text()).toContain('You’re invited to a project.');
    expect($(wrapper, 'invite-note').text()).toContain('accept the invitation in the project switcher');
    expect($(wrapper, 'register').exists()).toBe(false);
  });

  it.each([
    ['malformed', `/register?invite=za_i_short`],
    ['noncanonical', `/register?invite=${NONCANONICAL}`],
    ['another kind of token', `/register?invite=za_v_${'Q'.repeat(43)}`],
    ['repeated', `/register?invite=${I_TOKEN}&invite=${I_TOKEN}`],
    ['empty', `/register?invite=`],
  ])('a %s invite is a dead link without asking the server, and leaves the address too', async (_name, path) => {
    const server = inviteReceiver();
    const { wrapper, router } = await mountWithPasskeys(server.fetch, path, fakeWebAuthn().browser);
    expect(router.currentRoute.value.query.invite).toBeUndefined();
    expect($(wrapper, 'invite-invalid').text()).toContain('This invitation link doesn’t work');
    expect(inviteCalls(server.fetch)).toEqual([]);
  });

  it.each(['/register', '/register?email=friend%40example.com'])('%s without invite is the open sign-up, unchanged', async (path) => {
    const server = inviteReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, path, fakeWebAuthn().browser);
    expect($(wrapper, 'register').exists()).toBe(true);
    expect($(wrapper, 'register-submit').text()).toBe('Continue with passkey');
    expect($(wrapper, 'invite').exists()).toBe(false);
    expect(inviteCalls(server.fetch)).toEqual([]);
  });

  it('a failed boot never sees the token: the address is clean before the first request, and Retry still signs up', async () => {
    const browser = openInBrowser(link());
    let up = false;
    const atFirstRequest: string[] = [];
    const server = inviteReceiver();
    const fetch = vi.fn(async (url: string, init?: RequestInit) => {
      if (atFirstRequest.length === 0) atFirstRequest.push(window.location.href, JSON.stringify(window.history.state));
      if (!up) throw new TypeError('Failed to fetch');
      return server.fetch(url, init);
    });
    const { wrapper, router } = await browser.mount(fetch);
    await vi.waitFor(() => expect($(wrapper, 'boot-error').exists()).toBe(true));
    expect(atFirstRequest.join(' ')).not.toContain('za_i_');
    expect(window.location.href).not.toContain('za_i_');
    expect(window.location.hash).toBe('#/register?email=typed%40example.com');
    expect(browser.writes()).not.toContain('za_i_');
    expect(router.currentRoute.value.query.email).toBe('typed@example.com');

    up = true;
    await click(wrapper, 'boot-retry');
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
    expect(bodyOf(server.fetch, INSPECT)).toEqual({ token: I_TOKEN });
  });

  it('an in-app push to an invitation never writes its token to the history, on either entry', async () => {
    const browser = openInBrowser('/forgot-password');
    const server = inviteReceiver();
    const { wrapper, router } = await browser.mount(server.fetch);
    await router.push(link());
    await settle();
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
    expect(browser.writes()).not.toContain('za_i_');
    expect(window.location.href).not.toContain('za_i_');
    expect(bodyOf(server.fetch, INSPECT)).toEqual({ token: I_TOKEN });
  });

  it('an invitation pasted into an open tab replaces its own history entry', async () => {
    const browser = openInBrowser('/forgot-password');
    const server = inviteReceiver();
    const { wrapper } = await browser.mount(server.fetch);
    const pushes = vi.spyOn(window.history, 'pushState');
    window.history.pushState(null, '', `/#${link()}`); // what the browser does for a pasted URL
    pushes.mockClear();
    window.dispatchEvent(new PopStateEvent('popstate', { state: null }));
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
    expect(pushes).not.toHaveBeenCalled();
    expect(window.location.href).not.toContain('za_i_');
    expect(JSON.stringify(window.history.state)).not.toContain('za_i_');
    expect(bodyOf(server.fetch, INSPECT)).toEqual({ token: I_TOKEN });
  });

  it('a later link without a token supersedes a held invitation (boot offline meanwhile)', async () => {
    let up = false;
    const server = inviteReceiver();
    const fetch = vi.fn(async (url: string, init?: RequestInit) => {
      if (!up) throw new TypeError('Failed to fetch');
      return server.fetch(url, init);
    });
    const { wrapper, router } = await mountWithPasskeys(fetch, link(), fakeWebAuthn().browser);
    await vi.waitFor(() => expect($(wrapper, 'boot-error').exists()).toBe(true));
    await router.push('/register?email=other%40example.com');
    await settle();
    up = true;
    await click(wrapper, 'boot-retry');
    await vi.waitFor(() => expect($(wrapper, 'register').exists()).toBe(true));
    expect(wrapper.find<HTMLInputElement>('[data-testid="register-email"]').element.value).toBe('other@example.com');
    expect(inviteCalls(server.fetch)).toEqual([]);
  });

  it.each([
    ['verify', `/verify?token=za_v_${'Q'.repeat(43)}`],
    ['reset', `/reset-password?token=za_r_${'Q'.repeat(43)}`],
  ])('a %s link leaves the address before the session boots, too', async (_name, path) => {
    const fetch = vi.fn(async () => {
      throw new TypeError('Failed to fetch');
    });
    const { wrapper, router } = await mountWithPasskeys(fetch, path, fakeWebAuthn().browser);
    await vi.waitFor(() => expect($(wrapper, 'boot-error').exists()).toBe(true));
    expect(router.currentRoute.value.query.token).toBeUndefined();
  });

  it('a second invitation on the same screen replaces the first: its token leaves the address and it is inspected', async () => {
    let answer: (r: Response) => void = () => {};
    const server = inviteReceiver({
      [INSPECT]: (_url: string, init?: RequestInit) =>
        String(init?.body).includes(I_TOKEN) ? new Promise<Response>((r) => (answer = r)) : json(inviteInfo('operator', false, 'second@example.com')),
    });
    const { wrapper, router } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    const first = callsTo(server.fetch, INSPECT)[0]!.init.signal!;

    await router.push(link(I_TOKEN_2));
    await settle();
    expect(router.currentRoute.value.query.invite).toBeUndefined();
    expect(first.aborted).toBe(true);
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
    expect(bodyOf(server.fetch, INSPECT, 1)).toEqual({ token: I_TOKEN_2 });
    expect(wrapper.find<HTMLInputElement>('[data-testid="invite-email"]').element.value).toBe('second@example.com');

    // The first invitation's late answer changes nothing.
    answer(json(inviteInfo('project', true, 'first@example.com')));
    await settle();
    expect($(wrapper, 'invite').exists()).toBe(true);

    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
    expect(bodyOf(server.fetch, BEGIN)).toEqual({ token: I_TOKEN_2 });
  });

  it('a signed-in browser goes to the dashboard and the token leaves the address', async () => {
    const server = inviteReceiver();
    server.state.loggedIn = true;
    const { wrapper, router } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await vi.waitFor(() => expect(router.currentRoute.value.path).not.toBe('/register'));
    expect(router.currentRoute.value.fullPath).not.toContain('za_i_');
    expect($(wrapper, 'invite').exists()).toBe(false);
    expect(inviteCalls(server.fetch)).toEqual([]);
  });
});

/* ═════════════════ Passkey ═════════════════ */

describe('passkey sign-up from the invitation', () => {
  it('operator invite: Terms first, then the browser prompt at once, and signed in without a mail', async () => {
    const server = inviteReceiver({ [INSPECT]: inviteInfo('operator') });
    const wa = fakeWebAuthn();
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), wa.browser);
    expect($(wrapper, 'invite-note').text()).toContain('You’re invited to ZeroAggro Cloud.');
    expect($(wrapper, 'invite-password').exists()).toBe(false);
    expect($(wrapper, 'invite-label').attributes('placeholder')).toBe('e.g. MacBook Pro or YubiKey');
    expect($(wrapper, 'invite-submit').text()).toBe('Create passkey & join');
    expect($(wrapper, 'invite-switch').text()).toBe('Use a password instead');
    expect($(wrapper, 'signup-steps').exists()).toBe(false);

    await submit(wrapper);
    expect($(wrapper, 'invite-terms-error').text()).toBe('Accept the Terms of Service to create an account.');
    expect(callsTo(server.fetch, BEGIN)).toEqual([]);
    expect(wa.calls).toEqual([]);

    await $(wrapper, 'invite-terms').setValue(true);
    expect($(wrapper, 'invite-terms-error').exists()).toBe(false);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
    expect($(wrapper, 'welcome').text()).toBe(PASSKEY_WELCOME);
    expect(bodyOf(server.fetch, BEGIN)).toEqual({ token: I_TOKEN });
    // A blank name is left out: the server names the passkey.
    expect(bodyOf(server.fetch, FINISH)).toEqual({ challenge_id: 'invite', response: REG_CREDENTIAL });
    expect(wa.calls.map((c) => c.kind)).toEqual(['create']);
    expect(callsTo(server.fetch, REGISTER)).toEqual([]);
    expect(callsTo(server.fetch, PASSWORD_SIGNUP)).toEqual([]);
    expect($(wrapper, 'register-sent').exists()).toBe(false);
  });

  it('project invite: the passkey gets its name, and the dashboard opens', async () => {
    const server = inviteReceiver();
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await fill(wrapper, { 'invite-label': ' iPhone 16 ' });
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').text()).toBe(PASSKEY_WELCOME));
    expect(bodyOf(server.fetch, FINISH)).toEqual({ challenge_id: 'invite', label: 'iPhone 16', response: REG_CREDENTIAL });
    expect($(wrapper, 'invite').exists()).toBe(false);
  });

  it('while the prompt is open: the waiting button and note, the form disabled', async () => {
    const server = inviteReceiver();
    const wa = fakeWebAuthn();
    const held = wa.hold();
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), wa.browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-submit').text()).toBe('Waiting for your passkey…');
    expect($(wrapper, 'invite-submit').attributes('disabled')).toBeDefined();
    expect($(wrapper, 'invite-waiting').text()).toContain('this device, a password manager, or a security key');
    expect($(wrapper, 'invite-switch').attributes('disabled')).toBeDefined();
    held.release();
    await vi.waitFor(() => expect($(wrapper, 'welcome').exists()).toBe(true));
  });

  it('a cancelled prompt is a calm note; the invitation still works, by passkey or password', async () => {
    const server = inviteReceiver();
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), wa.browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-error-cancelled').text()).toBe(
      'No passkey was created. The prompt was cancelled or timed out. Your invitation still works: try again, or use a password.',
    );
    expect(wrapper.find('[role="alert"]').exists()).toBe(false);
    expect(callsTo(server.fetch, FINISH)).toEqual([]);

    // Retry with the token still in memory.
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').text()).toBe(PASSKEY_WELCOME));
    expect(callsTo(server.fetch, BEGIN).map((c) => JSON.parse(String(c.init.body)))).toEqual([{ token: I_TOKEN }, { token: I_TOKEN }]);
  });

  it('after a cancelled prompt, "Use a password instead" signs up with the same link', async () => {
    const server = inviteReceiver();
    const wa = fakeWebAuthn();
    wa.fail('cancelled');
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), wa.browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await click(wrapper, 'invite-switch');
    expect($(wrapper, 'invite-error-cancelled').exists()).toBe(false);
    await fill(wrapper, { 'invite-password': PASSWORD });
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').text()).toBe(PASSWORD_WELCOME));
    expect(bodyOf(server.fetch, PASSWORD_SIGNUP)).toEqual({ token: I_TOKEN, password: PASSWORD });
  });

  it.each([
    ['begin', BEGIN],
    ['finish', FINISH],
  ])('a 409 on the %s (an account appeared meanwhile) shows the sign-in notice', async (_name, path) => {
    const server = inviteReceiver({ [path]: accountExists });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-exists-email').text()).toBe('invited@example.com');
    expect($(wrapper, 'invite-exists-sign-in').attributes('href')).toBe('/');
    expect($(wrapper, 'invite').exists()).toBe(false);
  });

  it.each([
    ['begin', BEGIN],
    ['finish', FINISH],
  ])('a dead token on the %s shows the dead-link notice', async (_name, path) => {
    const server = inviteReceiver({ [path]: invalidToken });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-invalid').text()).toContain('It may have expired or was already used');
    expect($(wrapper, 'invite').exists()).toBe(false);
  });

  it.each([
    ['403 (passkey-only accounts off)', err(403, 'forbidden')],
    ['404 (no passkeys)', err(404, 'not_found')],
  ])('a %s on the begin switches to the password form for good', async (_name, begin) => {
    const server = inviteReceiver({ [BEGIN]: begin });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-passkeys-refused').text()).toContain('Choose a password instead.');
    expect($(wrapper, 'invite-password').exists()).toBe(true);
    expect($(wrapper, 'invite-switch').exists()).toBe(false);
    expect($(wrapper, 'invite-error').exists()).toBe(false);
    await fill(wrapper, { 'invite-password': PASSWORD });
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').text()).toBe(PASSWORD_WELCOME));
  });

  it('429 counts down and keeps the button disabled; 503 says busy', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = inviteReceiver({ [BEGIN]: () => rateLimited(90) });
    const wa = fakeWebAuthn();
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), wa.browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-error').text()).toBe('Too many attempts.');
    expect($(wrapper, 'invite-error-wait').text()).toBe('Try again in 90 s.');
    expect($(wrapper, 'invite-submit').attributes('disabled')).toBeDefined();
    expect(wa.calls).toEqual([]);

    const busy = inviteReceiver({
      [FINISH]: () =>
        new Response(JSON.stringify(adrError('unavailable', 'busy')), { status: 503, headers: { 'Content-Type': 'application/json', 'Retry-After': '5' } }),
    });
    const second = await mountWithPasskeys(busy.fetch, link(), fakeWebAuthn().browser);
    await $(second.wrapper, 'invite-terms').setValue(true);
    await submit(second.wrapper);
    expect($(second.wrapper, 'invite-error').text()).toContain('busy right now (503)');
    expect($(second.wrapper, 'invite').exists()).toBe(true);
  });

  it('a result notice reached by submitting takes the focus', async () => {
    const server = inviteReceiver({ [BEGIN]: accountExists });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect(document.activeElement?.textContent).toBe('You already have an account');
  });

  it('leaving the screen aborts an open prompt', async () => {
    const wa = fakeWebAuthn();
    const held = wa.hold();
    const { wrapper, router } = await mountWithPasskeys(inviteReceiver().fetch, link(), wa.browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await router.push('/forgot-password');
    await settle();
    expect(held.aborted).toBe(true);
  });
});

/* ═════════════════ Password ═════════════════ */

describe('password sign-up from the invitation', () => {
  it.each([
    ['passkeys without passwordless sign-up', () => inviteReceiver({}, false), true],
    ['a browser without passkeys', () => inviteReceiver(), false],
  ])('%s: the password form only', async (_name, make, browserCan) => {
    const server = make();
    const wa = fakeWebAuthn(browserCan);
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), wa.browser);
    expect($(wrapper, 'invite-password').exists()).toBe(true);
    expect($(wrapper, 'invite-label').exists()).toBe(false);
    expect($(wrapper, 'invite-switch').exists()).toBe(false);
    expect($(wrapper, 'invite-submit').text()).toBe('Create account & join');
    expect($(wrapper, 'invite').text()).toContain('At least 10 characters. Creating the account signs you in right away.');
    expect($(wrapper, 'invite').text()).not.toContain('confirm your address');

    await fill(wrapper, { 'invite-password': 'short' });
    await submit(wrapper);
    expect($(wrapper, 'invite-password-error').text()).toBe('Use at least 10 characters.');
    expect($(wrapper, 'invite-terms-error').exists()).toBe(true);
    expect(callsTo(server.fetch, PASSWORD_SIGNUP)).toEqual([]);

    await fill(wrapper, { 'invite-password': PASSWORD });
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect($(wrapper, 'welcome').text()).toBe(PASSWORD_WELCOME));
    expect(bodyOf(server.fetch, PASSWORD_SIGNUP)).toEqual({ token: I_TOKEN, password: PASSWORD });
    expect(callsTo(server.fetch, REGISTER)).toEqual([]);
    expect(callsTo(server.fetch, BEGIN)).toEqual([]);
    expect(wa.calls).toEqual([]);
  });

  it('"Use a password instead" and back', async () => {
    const { wrapper } = await mountWithPasskeys(inviteReceiver().fetch, link(), fakeWebAuthn().browser);
    await click(wrapper, 'invite-switch');
    expect($(wrapper, 'invite-password').exists()).toBe(true);
    expect($(wrapper, 'invite-switch').text()).toBe('Use a passkey instead');
    await click(wrapper, 'invite-switch');
    expect($(wrapper, 'invite-label').exists()).toBe(true);
    expect($(wrapper, 'invite-password').exists()).toBe(false);
  });

  it('a password the server refuses shows under the field, and the form stays', async () => {
    const server = inviteReceiver({ [PASSWORD_SIGNUP]: err(400, 'invalid_request') }, false);
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await fill(wrapper, { 'invite-password': PASSWORD });
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-password-error').text()).toBe('This password isn’t accepted. Use at least 10 characters.');
    expect($(wrapper, 'invite').exists()).toBe(true);
  });

  it.each([
    ['409: an account appeared meanwhile', accountExists, 'invite-exists'],
    ['400 on token: the link died meanwhile', invalidToken, 'invite-invalid'],
  ])('%s', async (_name, answer, screen) => {
    const server = inviteReceiver({ [PASSWORD_SIGNUP]: answer }, false);
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await fill(wrapper, { 'invite-password': PASSWORD });
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, screen).exists()).toBe(true);
    expect($(wrapper, 'invite').exists()).toBe(false);
  });

  it('429 keeps the password and counts down', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = inviteReceiver({ [PASSWORD_SIGNUP]: () => rateLimited(120) }, false);
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await fill(wrapper, { 'invite-password': PASSWORD });
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    expect($(wrapper, 'invite-error').text()).toBe('Too many attempts.');
    expect($(wrapper, 'invite-error-wait').text()).toBe('Try again in 2 min.');
    expect($(wrapper, 'invite-submit').attributes('disabled')).toBeDefined();
    expect(wrapper.find<HTMLInputElement>('[data-testid="invite-password"]').element.value).toBe(PASSWORD);
  });

  it('a sign-up that completes after the user left never moves them off the page they went to', async () => {
    let answer: (r: Response) => void = () => {};
    // The cookie never sticks: /me answers 401, so the session falls back to sign-in.
    const server = inviteReceiver({ [PASSWORD_SIGNUP]: () => new Promise<Response>((r) => (answer = r)) }, false);
    const { wrapper, router } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await fill(wrapper, { 'invite-password': PASSWORD });
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await router.push('/forgot-password');
    await settle();
    await fill(wrapper, { 'forgot-email': 'draft@example.com' });
    const meCalls = callsTo(server.fetch, `${A}/me`).length;

    answer(json({ user: { id: 'u1', email: 'invited@example.com' } }));
    await vi.waitFor(() => expect(callsTo(server.fetch, `${A}/me`).length).toBeGreaterThan(meCalls));
    await settle();
    expect(router.currentRoute.value.path).toBe('/forgot-password');
    // No boot screen in between: the page and its draft stay.
    expect(wrapper.find<HTMLInputElement>('[data-testid="forgot-email"]').element.value).toBe('draft@example.com');
  });

  it('a passkey sign-up that completes after the user left still signs this browser in', async () => {
    let answer: () => void = () => {};
    const server = inviteReceiver({
      [FINISH]: () =>
        new Promise<Response>((r) => {
          answer = () => {
            server.state.loggedIn = true;
            r(json({ user: { id: 'u1', email: 'invited@example.com' } }));
          };
        }),
    });
    const { wrapper, router, ctx } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    await $(wrapper, 'invite-terms').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect(callsTo(server.fetch, FINISH)).toHaveLength(1));
    await router.push('/forgot-password');
    await settle();
    await fill(wrapper, { 'forgot-email': 'draft@example.com' });

    answer();
    await vi.waitFor(() => expect(ctx.session?.state.phase).toBe('ready'));
    await settle();
    // Forgot password also shows signed in: the user stays where they went.
    expect(router.currentRoute.value.path).toBe('/forgot-password');
    expect(wrapper.find<HTMLInputElement>('[data-testid="forgot-email"]').element.value).toBe('draft@example.com');
  });
});

/* ═════════════════ Dead ends and retries ═════════════════ */

describe('what the inspection finds', () => {
  it.each([
    ['project', 'Sign in to accept your invitation: it waits in the project switcher.'],
    ['operator', 'Sign in with it to continue.'],
  ])('an address with an account (%s invite): the sign-in notice, no form', async (kind, text) => {
    const server = inviteReceiver({ [INSPECT]: inviteInfo(kind, true, 'sam@example.com') });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    expect($(wrapper, 'invite-exists-text').text()).toContain('You already have a ZeroAggro account for sam@example.com.');
    expect($(wrapper, 'invite-exists-text').text()).toContain(text);
    expect($(wrapper, 'invite-exists-sign-in').text()).toBe('Sign in');
    expect($(wrapper, 'invite-submit').exists()).toBe(false);
    expect(callsTo(server.fetch, BEGIN)).toEqual([]);

    await click(wrapper, 'invite-exists-sign-in');
    await vi.waitFor(() => expect($(wrapper, 'login').exists()).toBe(true));
  });

  it('a dead token: the notice, and "Create an account" opens the ordinary form, empty', async () => {
    const server = inviteReceiver({ [INSPECT]: invalidToken });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    expect($(wrapper, 'invite-invalid').text()).toContain('a newer invitation replaced it');
    expect($(wrapper, 'invite-invalid-sign-in').attributes('href')).toBe('/');
    // Nobody acted yet: the notice leaves the focus alone.
    expect(document.activeElement?.tagName).not.toBe('H1');

    await click(wrapper, 'invite-invalid-register');
    expect($(wrapper, 'register').exists()).toBe(true);
    // The link's `email` is not the server's word: the form starts empty.
    expect(wrapper.find<HTMLInputElement>('[data-testid="register-email"]').element.value).toBe('');
    expect($(wrapper, 'register-invite-note').exists()).toBe(false);
    await fill(wrapper, { 'register-email': 'me@example.com' });
    await $(wrapper, 'register-terms').setValue(true);
    await submit(wrapper);
    expect(bodyOf(server.fetch, REGISTER)).toEqual({ email: 'me@example.com', method: 'passkey' });
    expect(callsTo(server.fetch, INSPECT)).toHaveLength(1);
  });

  it('429: a countdown, then Retry inspects again', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    let limited = true;
    const server = inviteReceiver({ [INSPECT]: () => (limited ? rateLimited(30) : json(inviteInfo())) });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    expect($(wrapper, 'invite-inspect-error').text()).toBe('Too many invitation requests from this connection.');
    expect($(wrapper, 'invite-inspect-error-wait').text()).toBe('Try again in 30 s.');
    expect($(wrapper, 'invite-retry').attributes('disabled')).toBeDefined();

    limited = false;
    vi.advanceTimersByTime(30_000);
    await settle();
    expect($(wrapper, 'invite-retry').attributes('disabled')).toBeUndefined();
    await click(wrapper, 'invite-retry');
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
    expect(callsTo(server.fetch, INSPECT)).toHaveLength(2);
  });

  it('no network, then Retry', async () => {
    let offline = true;
    const server = inviteReceiver({
      [INSPECT]: () => (offline ? Promise.reject(new TypeError('Failed to fetch')) : json(inviteInfo())),
    });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    expect($(wrapper, 'invite-unreachable').text()).toContain('Couldn’t check your invitation');
    expect($(wrapper, 'invite-inspect-error').text()).toBe('Couldn’t reach the server. Check the connection and try again.');
    offline = false;
    await click(wrapper, 'invite-retry');
    await vi.waitFor(() => expect($(wrapper, 'invite').exists()).toBe(true));
  });

  it('a 503 says the server could not check the invitation', async () => {
    const server = inviteReceiver({ [INSPECT]: err(503, 'unavailable') });
    const { wrapper } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    expect($(wrapper, 'invite-inspect-error').text()).toBe('The server couldn’t check your invitation right now (503). Try again in a moment.');
  });

  it('leaving while the inspection runs aborts it and drops its answer', async () => {
    let answer: (r: Response) => void = () => {};
    const server = inviteReceiver({ [INSPECT]: () => new Promise<Response>((r) => (answer = r)) });
    const { wrapper, router } = await mountWithPasskeys(server.fetch, link(), fakeWebAuthn().browser);
    const signal = callsTo(server.fetch, INSPECT)[0]!.init.signal!;
    await router.push('/forgot-password');
    await settle();
    expect(signal.aborted).toBe(true);
    answer(json(inviteInfo()));
    await settle();
    expect($(wrapper, 'invite').exists()).toBe(false);
  });
});

/* ═════════════════ Other mailed links ═════════════════ */

describe('a newer reset link', () => {
  it('an older reset that completes late never sends the newer form to sign-in', async () => {
    let answer: () => void = () => {};
    const server = receiver('cloud', {
      [`${A}/auth/reset-password`]: () => new Promise<Response>((r) => (answer = () => r(new Response(null, { status: 204 })))),
    });
    const { wrapper, router } = await mountWithPasskeys(server.fetch, `/reset-password?token=za_r_${'R'.repeat(43)}`, fakeWebAuthn(false).browser);
    await fill(wrapper, { 'reset-password-input': PASSWORD });
    await submit(wrapper);
    await vi.waitFor(() => expect(callsTo(server.fetch, `${A}/auth/reset-password`)).toHaveLength(1));

    await router.push(`/reset-password?token=za_r_${'S'.repeat(43)}`);
    await settle();
    expect(router.currentRoute.value.query.token).toBeUndefined();
    await fill(wrapper, { 'reset-password-input': 'draft password here' });
    answer();
    await settle();
    expect(router.currentRoute.value.path).toBe('/reset-password');
    expect(wrapper.find<HTMLInputElement>('[data-testid="reset-password-input"]').element.value).toBe('draft password here');
    expect($(wrapper, 'login').exists()).toBe(false);
  });
});

/* ═════════════════ Pure rules and the client ═════════════════ */

describe('invite rules', () => {
  it('findInviteToken takes exactly a za_i_ token', () => {
    expect(findInviteToken(I_TOKEN)).toBe(I_TOKEN);
    expect(findInviteToken(I_TOKEN_2)).toBe(I_TOKEN_2);
    for (const bad of [undefined, null, '', 'za_i_', NONCANONICAL, `${I_TOKEN}x`, ` ${I_TOKEN}`, I_TOKEN.replace('za_i_', 'za_v_'), `za_i_${'+'.repeat(43)}`, [I_TOKEN]]) {
      expect(findInviteToken(bad), String(bad)).toBeNull();
    }
  });

  const api = (status: number, code: string, field?: string, retryAfterSec?: number) =>
    new ApiError(status, '/x', 'refused', code as never, field, retryAfterSec);

  it('inviteDeadEnd: 400 on token and 409 only', () => {
    expect(inviteDeadEnd(api(400, 'invalid_request', 'token'))).toBe('invalid');
    expect(inviteDeadEnd(api(409, 'conflict'))).toBe('exists');
    expect(inviteDeadEnd(api(400, 'invalid_request', 'challenge_id'))).toBeNull();
    expect(inviteDeadEnd(api(429, 'rate_limited'))).toBeNull();
    expect(inviteDeadEnd(new Error('x'))).toBeNull();
    expect(invitePasskeysRefused(api(403, 'forbidden'))).toBe(true);
    expect(invitePasskeysRefused(api(404, 'not_found'))).toBe(true);
    expect(invitePasskeysRefused(api(409, 'conflict'))).toBe(false);
  });

  it('describeInviteError maps each answer', () => {
    const now = 1_000_000;
    expect(describeInviteError(api(400, 'invalid_request'), 'inspect', now)).toBe('invalid');
    expect(describeInviteError(api(400, 'invalid_request'), 'password', now)).toMatchObject({ field: 'password' });
    expect(describeInviteError(api(429, 'rate_limited', undefined, 7), 'password', now)).toEqual({
      message: 'Too many attempts.',
      retryAt: now + 7000,
      field: null,
    });
    expect(describeInviteError(api(500, 'internal_error'), 'password', now)).toMatchObject({
      message: 'The server couldn’t create the account right now (500). Your invitation still works: try again.',
      retryAt: null,
    });
    expect(describeInviteError(api(418, 'internal_error'), 'inspect', now)).toMatchObject({ message: 'The request failed (418). Try again.' });
  });

  it('the client parses inspect and refuses a malformed answer', async () => {
    const answer = (body: unknown) => createAuthClient({ fetch: vi.fn(async () => json(body)) });
    await expect(answer(inviteInfo('project', true)).inspectInvite(I_TOKEN)).resolves.toEqual({
      email: 'invited@example.com',
      kind: 'project',
      existingAccount: true,
    });
    // An unknown kind reads as the cloud invitation.
    await expect(answer(inviteInfo('team')).inspectInvite(I_TOKEN)).resolves.toMatchObject({ kind: 'operator' });
    for (const bad of [{}, { email: '', kind: 'project', existing_account: false }, { email: 'a@b.c', kind: 'project' }]) {
      await expect(answer(bad).inspectInvite(I_TOKEN), JSON.stringify(bad)).rejects.toBeInstanceOf(ApiError);
    }
  });
});
