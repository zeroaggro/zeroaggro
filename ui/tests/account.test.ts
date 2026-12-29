import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import type { FetchLike } from '../src/api/http';
import { mapAccount } from '../src/api/map';
import { isWireMeResponse } from '../src/api/wire';
import { emailInitials, membershipCounts } from '../src/domain/account';
import { formatDate } from '../src/domain/format';
import { useAppState } from '../src/state/appState';
import { adrCloudMe, adrIssue, adrProjects, adrSources, fakeServer, json, signedIn } from './adrFixtures';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';

/** A signed-in receiver with the read API for project "home", plus per-path overrides. */
function receiver(kind: 'relay' | 'cloud', overrides: Record<string, unknown> = {}) {
  return fakeServer({
    ...signedIn(kind),
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': (url: string) => json({ issues: url.includes('status=resolved') ? [] : [adrIssue()] }),
    '/api/v1/projects/home/sources': adrSources(),
    '/api/v1/auth/logout': () => new Response(null, { status: 204 }),
    ...overrides,
  });
}

let mounted: VueWrapper | null = null;

async function mountHttp(fetch: FetchLike, path: string) {
  const ctx = await buildApi({ mode: 'http', fetch });
  const m = await mountRoot(path, ctx);
  mounted = m.wrapper;
  return m;
}

const meWith = (roles: string[], verified = true) => ({
  ...adrCloudMe(),
  user: { ...adrCloudMe().user, email_verified: verified },
  projects: roles.map((role, i) => ({ project: { id: `p${i}`, name: `P${i}`, plan_tier: 'free', created_at: '2026-03-03T09:00:00Z' }, role })),
});

describe('GET /api/v1/me (cloud) wire validator and mapping', () => {
  it('accepts the ADR body and maps user and memberships', () => {
    const body = adrCloudMe();
    expect(isWireMeResponse(body)).toBe(true);
    expect(mapAccount(body)).toEqual({
      user: { id: 'u1', email: 'a@example.com', created_at: '2026-03-03T09:00:00Z', email_verified: true, has_password: true },
      memberships: [{ project: { id: 'home', name: 'Home', plan_tier: 'free', created_at: '2026-03-03T09:00:00Z' }, role: 'owner' }],
      passkey_count: 0,
    });
  });

  it('maps the passkey factors (#238): has_password and passkey_count', () => {
    const body = { ...adrCloudMe(), user: { ...adrCloudMe().user, has_password: false }, passkey_count: 2 };
    expect(isWireMeResponse(body)).toBe(true);
    const a = mapAccount(body);
    expect(a.user.has_password).toBe(false);
    expect(a.passkey_count).toBe(2);
    expect(isWireMeResponse({ ...adrCloudMe(), passkey_count: -1 })).toBe(false);
    expect(isWireMeResponse({ ...adrCloudMe(), passkey_count: '2' })).toBe(false);
    expect(isWireMeResponse({ ...adrCloudMe(), user: { ...adrCloudMe().user, has_password: 'no' } })).toBe(false);
  });

  it('rejects the relay body, the old login-only user and malformed memberships', () => {
    expect(isWireMeResponse({ auth: 'session' })).toBe(false);
    expect(isWireMeResponse({ user: { id: 'u1', email: 'a@example.com' }, projects: [] })).toBe(false);
    expect(isWireMeResponse({ user: adrCloudMe().user })).toBe(false);
    expect(isWireMeResponse({ user: adrCloudMe().user, projects: null })).toBe(false);
    expect(isWireMeResponse({ ...adrCloudMe(), user: { ...adrCloudMe().user, created_at: 'yesterday' } })).toBe(false);
    expect(isWireMeResponse({ ...adrCloudMe(), user: { ...adrCloudMe().user, email_verified: 'yes' } })).toBe(false);
    expect(isWireMeResponse({ ...adrCloudMe(), projects: [{ project: { id: 'x', name: 'X' }, role: 'owner' }] })).toBe(false);
    expect(isWireMeResponse({ ...adrCloudMe(), projects: [{ id: 'x', name: 'X', role: 'owner' }] })).toBe(false);
  });

  it('an unknown role passes the guard and maps to viewer; unknown fields are ignored', () => {
    const body = { ...meWith(['admin']), extra: 1 };
    expect(isWireMeResponse(body)).toBe(true);
    expect(mapAccount(body).memberships[0]!.role).toBe('viewer');
  });
});

describe('account domain helpers', () => {
  it('counts owned projects vs every other role', () => {
    expect(membershipCounts(mapAccount(meWith(['owner', 'editor', 'owner', 'viewer'])))).toEqual({ owner: 2, member: 2 });
    expect(membershipCounts(mapAccount(meWith([])))).toEqual({ owner: 0, member: 0 });
  });

  it('formats dates and email initials', () => {
    expect(formatDate(new Date(2026, 2, 3, 12).getTime())).toBe('3 Mar 2026');
    expect(emailInitials('sam.rivera@example.com')).toBe('SR');
    expect(emailInitials('a@example.com')).toBe('A');
    expect(emailInitials('@x')).toBe('?');
  });
});

describe('Account page (#/account)', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('cloud: renders the profile, keeps the project for the switcher and marks no project view', async () => {
    const server = receiver('cloud', { '/api/v1/me': meWith(['owner', 'owner', 'editor']) });
    const { wrapper, router } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="account"]').exists()).toBe(true));

    expect(router.currentRoute.value.fullPath).toBe('/account');
    expect(useAppState().state.projectId).toBe('home');
    expect(wrapper.find('[data-testid="account-email"]').text()).toBe('a@example.com');
    expect(wrapper.find('[data-testid="email-confirmed"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="account-projects"]').text()).toBe('Owner of 2 · member of 1');
    expect(wrapper.find('[data-testid="account-since"]').text()).toMatch(/^\d{1,2} Mar 2026$/);
    expect(wrapper.find('[data-testid="export"]').attributes('disabled')).toBeUndefined();
    expect(wrapper.find('[data-testid="delete"]').attributes('aria-disabled')).toBeUndefined();
    expect(wrapper.find('[data-testid="dsgvo"]').findAll('.export-what span').length).toBe(4);

    // Shell: the account entry is on, no project view or mobile tab is, the crumb is just "Account".
    expect(wrapper.find('[data-testid="account-entry"]').classes()).toContain('on');
    expect(wrapper.find('[data-testid="account-entry"]').text()).toContain('a@example.com');
    expect(wrapper.find('[data-testid="account-entry"]').text()).toContain('Account · sign out');
    expect(wrapper.findAll('.nav-i.on')).toHaveLength(0);
    expect(wrapper.findAll('.tab.on')).toHaveLength(0);
    expect(wrapper.find('.topbar .crumb').text()).toBe('Account');
    expect(wrapper.find('.proj-btn').exists()).toBe(true);
    // The only sign-out on the cloud is the page's.
    expect(wrapper.findAll('[data-testid="sign-out"]')).toHaveLength(1);

    // /me is read through the read client: cookie-only, no Authorization header.
    const me = server.fetch.mock.calls.filter((c) => String(c[0]) === '/api/v1/me');
    expect(me.length).toBeGreaterThanOrEqual(2);
    for (const c of me) expect(new Headers((c[1] as RequestInit).headers).has('Authorization')).toBe(false);
  });

  it('cloud: an unconfirmed email shows the warn badge', async () => {
    const server = receiver('cloud', { '/api/v1/me': meWith(['owner'], false) });
    const { wrapper } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="account"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="email-unconfirmed"]').text()).toBe('Unconfirmed');
    expect(wrapper.find('[data-testid="email-confirmed"]').exists()).toBe(false);
  });

  it('cloud: the sidebar entry and the phone avatar open the page; views navigate back with the kept project', async () => {
    const server = receiver('cloud');
    const { wrapper, router } = await mountHttp(server.fetch, '/home/dashboard');
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.find('[data-testid="account-entry"]').classes()).not.toContain('on');

    await wrapper.find('[data-testid="account-entry"]').trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/account');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="account"]').exists()).toBe(true));

    await wrapper.findAll('.nav-i')[2]!.trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/home/sinks');

    await wrapper.find('[data-testid="account-entry-mobile"]').trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/account');
  });

  it('cloud: sign out on the page ends the session', async () => {
    const server = receiver('cloud');
    const { wrapper } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="account"]').exists()).toBe(true));
    await wrapper.find('[data-testid="sign-out"]').trigger('click');
    await settle();
    expect(server.urls()).toContain('/api/v1/auth/logout');
    expect(wrapper.find('[data-testid="login-notice"]').text()).toBe('You are signed out.');
  });

  it('cloud: a malformed /me shows the error state, not the profile', async () => {
    // The boot's /me (auth client, status only) succeeds; the account read gets a bad body.
    let calls = 0;
    const server = receiver('cloud', { '/api/v1/me': () => json(calls++ === 0 ? adrCloudMe() : { user: { id: 'u1' }, projects: [] }) });
    const { wrapper } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(wrapper.text()).toContain('Couldn’t load your account'));
    expect(wrapper.find('[data-testid="account"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="account-entry"]').text()).toContain('Account · sign out');
  });

  it('cloud: the page and its sign out render while the project list fails', async () => {
    const server = receiver('cloud', {
      '/api/v1/projects': () => json({ error: { code: 'internal', message: 'boom' } }, 500),
    });
    const { wrapper } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="account"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="sign-out"]').exists()).toBe(true);
  });

  it('cloud: a 401 on the account read drops to the login view', async () => {
    let calls = 0;
    const server = receiver('cloud', {
      '/api/v1/me': () => (calls++ === 0 ? json(adrCloudMe()) : json({ error: { code: 'unauthorized', message: 'unauthorized' } }, 401)),
    });
    const { wrapper } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
  });

  it('relay: no account page or entry; #/account goes to the first project, sign out stays in the sidebar', async () => {
    const server = receiver('relay');
    const { wrapper, router } = await mountHttp(server.fetch, '/account');
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/home/dashboard'));
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="issue"]').length).toBe(1));
    expect(wrapper.find('[data-testid="account-entry"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="account-entry-mobile"]').exists()).toBe(false);
    expect(wrapper.find('.side [data-testid="sign-out"]').exists()).toBe(true);
    // The relay's /me body is never read as an account.
    expect(server.urls().filter((u) => u === '/api/v1/me')).toHaveLength(1);
  });

  it('fixture: #/account redirects to the first project; the demo user row stays', async () => {
    const { wrapper, router } = await mountApp('/account');
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/home/dashboard'));
    mounted = wrapper;
    expect(wrapper.find('[data-testid="account-entry"]').exists()).toBe(false);
    expect(wrapper.find('.side .me .me-txt').exists()).toBe(true);
  });

  it('"account" is never parsed as a project id', async () => {
    const { router } = await mountApp('/home/dashboard');
    expect(router.resolve('/account').name).toBe('account');
    expect(router.resolve('/account').params.projectId).toBeUndefined();
  });

  it('Team & Settings no longer carries the DSGVO card', async () => {
    const { wrapper } = await mountApp('/home/team');
    mounted = wrapper;
    expect(wrapper.text()).toContain('Agent ingest tokens');
    expect(wrapper.text()).not.toContain('Your data (DSGVO)');
    expect(wrapper.text()).not.toContain('Download my data');
  });
});
