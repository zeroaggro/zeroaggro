import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { buildApi } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import { LEGAL_LINKS } from '../src/domain/legal';
import { adrIssue, adrProjects, adrSources, fakeServer, json, signedIn } from './adrFixtures';
import { receiver as loggedOut, unmountAll, track, mountHttp } from './authHarness';
import { mountApp, mountRoot, resetSingletons } from './helpers';

/** A signed-in receiver with the read API for project "home". */
function signedInReceiver(kind: 'relay' | 'cloud') {
  return fakeServer({
    ...signedIn(kind),
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': (url: string) => json({ issues: url.includes('status=resolved') ? [] : [adrIssue()] }),
    '/api/v1/projects/home/sources': adrSources(),
  });
}

/** Every legal footer on the page, as [label, href, target, rel] rows. */
function legalRows(wrapper: VueWrapper, scope = '') {
  return wrapper.findAll(`${scope} [data-testid="legal-links"]`).map((nav) =>
    nav.findAll('a').map((a) => [a.text(), a.attributes('href'), a.attributes('target'), a.attributes('rel')]),
  );
}

const EXPECTED = [
  ['Legal Notice (Impressum)', 'https://zeroaggro.com/imprint', '_blank', 'noopener noreferrer'],
  ['Privacy', 'https://zeroaggro.com/privacy', '_blank', 'noopener noreferrer'],
  ['Terms', 'https://zeroaggro.com/terms', '_blank', 'noopener noreferrer'],
];

beforeEach(() => resetSingletons());
afterEach(() => unmountAll());

describe('legal links (§ 5 DDG, cloud only)', () => {
  it('the shared list is Legal Notice (Impressum), Privacy, Terms on zeroaggro.com', () => {
    expect(LEGAL_LINKS.map((l) => [l.label, l.href])).toEqual(EXPECTED.map(([label, href]) => [label, href]));
  });

  it.each(['/', '/register', '/resend-verification', '/forgot-password', '/reset-password?token=za_r_x', `/verify?token=za_v_${'Q'.repeat(39)}3f9a`])(
    'cloud, logged out: %s shows the legal footer once',
    async (path) => {
      const { wrapper } = await mountHttp(loggedOut('cloud').fetch, path);
      expect(legalRows(wrapper)).toEqual([EXPECTED]);
    },
  );

  it.each([
    ['cloud', 1],
    ['relay', 0],
  ] as const)('%s: the "Can’t reach the server" screen after /server answered shows %i legal footer(s)', async (kind, n) => {
    const server = loggedOut(kind, { '/api/v1/me': () => json({ error: { code: 'unavailable', message: 'down' } }, 503) });
    const { wrapper } = await mountHttp(server.fetch, '/');
    expect(wrapper.find('[data-testid="boot-error"]').exists()).toBe(true);
    expect(legalRows(wrapper)).toEqual(n ? [EXPECTED] : []);
  });

  it.each(['/', '/register'])('relay, logged out: %s shows no legal links', async (path) => {
    const { wrapper } = await mountHttp(loggedOut('relay').fetch, path);
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="legal-links"]').exists()).toBe(false);
    expect(wrapper.html()).not.toContain('zeroaggro.com/');
  });

  it('cloud, signed in: the sidebar foot and the narrow-screen footer under the view both link', async () => {
    const ctx = await buildApi({ mode: 'http', fetch: signedInReceiver('cloud').fetch });
    const { wrapper } = track(await mountRoot('/home/dashboard', ctx));
    expect(wrapper.find('[data-testid="account-entry"]').exists()).toBe(true);
    expect(legalRows(wrapper, '.side')).toEqual([EXPECTED]);
    expect(legalRows(wrapper, 'main.view')).toEqual([EXPECTED]);
    expect(wrapper.find('.side [data-testid="legal-links"]').classes()).toContain('side-legal');
    expect(wrapper.find('main.view [data-testid="legal-links"]').classes()).toContain('view-legal');
  });

  it('cloud, signed in: the Account page keeps the footer under it', async () => {
    const ctx = await buildApi({ mode: 'http', fetch: signedInReceiver('cloud').fetch });
    const { wrapper } = track(await mountRoot('/account', ctx));
    expect(legalRows(wrapper, 'main.view')).toEqual([EXPECTED]);
  });

  it('relay, signed in: no legal links anywhere', async () => {
    const ctx = await buildApi({ mode: 'http', fetch: signedInReceiver('relay').fetch });
    const { wrapper } = track(await mountRoot('/home/dashboard', ctx));
    expect(wrapper.find('[data-testid="sign-out"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="legal-links"]').exists()).toBe(false);
    expect(wrapper.html()).not.toContain('zeroaggro.com/');
  });

  it('demo (fixture mode): no legal links anywhere', async () => {
    const { wrapper } = track(await mountApp('/home/dashboard', createFixtureApi()));
    expect(wrapper.find('.side').exists()).toBe(true);
    expect(wrapper.find('[data-testid="legal-links"]').exists()).toBe(false);
    expect(wrapper.html()).not.toContain('zeroaggro.com/');
  });
});
