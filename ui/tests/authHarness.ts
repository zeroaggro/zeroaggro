/**
 * A fake receiver for the http-mode session and the cloud's logged-out account routes, plus the
 * form helpers the sign-in and account-screen tests share.
 */
import type { VueWrapper } from '@vue/test-utils';
import { buildApi } from '../src/api';
import type { FetchLike } from '../src/api/http';
import { adrError, adrIssue, adrProjects, adrServerInfo, adrSources, fakeServer, json, signedIn } from './adrFixtures';
import { mountRoot, settle, type Mounted } from './helpers';

export type Route = unknown | ((url: string, init?: RequestInit) => Response | Promise<Response>);

export const noContent = () => new Response(null, { status: 204 });
export const unauthorized = () => json(adrError('unauthorized', 'unauthorized'), 401);
/** The 202 every accepted register and resend gets (ADR 0005). */
export const verificationSent = () => json({ status: 'verification_sent' }, 202);

/** A JSON error response with a Retry-After header. */
export function rateLimited(retryAfterSec: number) {
  return new Response(JSON.stringify(adrError('rate_limited', 'too many attempts')), {
    status: 429,
    headers: { 'Content-Type': 'application/json', 'Retry-After': String(retryAfterSec) },
  });
}

/**
 * A receiver with the read API for project "home". `/me` answers 401 until a login (or, on the
 * cloud, an email verification) succeeds, like a fresh browser without the cookie; `loggedIn`
 * can be flipped to expire the session. Register and resend answer the 202 of ADR 0005.
 */
export function receiver(kind: 'relay' | 'cloud', overrides: Record<string, Route> = {}) {
  const state = { loggedIn: false };
  const guarded = (body: unknown) => () => (state.loggedIn ? json(body) : unauthorized());
  const signIn = () => {
    state.loggedIn = true;
    return kind === 'relay' ? noContent() : json({ user: { id: 'u1', email: 'a@example.com' } });
  };
  const server = fakeServer({
    '/api/v1/server': adrServerInfo(kind),
    '/api/v1/me': () => (state.loggedIn ? json(signedIn(kind)['/api/v1/me']) : unauthorized()),
    '/api/v1/auth/login': signIn,
    '/api/v1/auth/logout': () => {
      state.loggedIn = false;
      return noContent();
    },
    ...(kind === 'cloud'
      ? {
          '/api/v1/auth/register': verificationSent,
          '/api/v1/auth/resend-verification': verificationSent,
          '/api/v1/auth/verify-email': signIn,
        }
      : {}),
    '/api/v1/projects': guarded(adrProjects()),
    '/api/v1/projects/home/issues': (url: string) =>
      state.loggedIn ? json({ issues: url.includes('status=resolved') ? [] : [adrIssue()] }) : unauthorized(),
    '/api/v1/projects/home/sources': guarded(adrSources()),
    ...overrides,
  });
  return { ...server, state };
}

/** Requests to `path` (without query) as [url, init] pairs. */
export function callsTo(fetch: { mock: { calls: unknown[][] } }, path: string) {
  return fetch.mock.calls.filter((c) => String(c[0]).split('?')[0] === path).map((c) => ({ url: String(c[0]), init: (c[1] ?? {}) as RequestInit }));
}

/** The JSON body of the `i`-th request to `path`. */
export function bodyOf(fetch: { mock: { calls: unknown[][] } }, path: string, i = 0): unknown {
  return JSON.parse(String(callsTo(fetch, path)[i]!.init.body));
}

let mounted: VueWrapper[] = [];

/** Remembers a mount for unmountAll. */
export function track(m: Mounted): Mounted {
  mounted.push(m.wrapper);
  return m;
}

/** Unmounts every tracked mount and clears the page (afterEach). */
export function unmountAll(): void {
  for (const w of mounted) w.unmount();
  mounted = [];
  document.body.innerHTML = '';
}

/** Mounts Root in http mode against `fetch` at `path`. */
export async function mountHttp(fetch: FetchLike, path = '/home/dashboard'): Promise<Mounted> {
  const ctx = await buildApi({ mode: 'http', fetch });
  return track(await mountRoot(path, ctx));
}

export async function fill(wrapper: VueWrapper, values: Record<string, string>) {
  for (const [id, v] of Object.entries(values)) await wrapper.find(`[data-testid="${id}"]`).setValue(v);
}

export async function submit(wrapper: VueWrapper) {
  await wrapper.find('form').trigger('submit');
  await settle();
}
