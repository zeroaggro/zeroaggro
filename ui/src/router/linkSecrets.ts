import { ref, type Ref } from 'vue';
import { isNavigationFailure, NavigationFailureType, type RouteLocationNormalized, type Router } from 'vue-router';
import { PUBLIC_ROUTE, publicRoutes } from './publicRoutes';

/**
 * The query parameter that carries a mailed link's secret, per logged-out route: the cloud's
 * tokenLink (`#/verify?token=…`, `#/reset-password?token=…`) and invite link (`#/register?invite=…`,
 * #244). The secret sits in the URL fragment, which the browser never sends to a server.
 */
const LINK_SECRET_PARAM: Readonly<Record<string, string>> = {
  [PUBLIC_ROUTE.register]: 'invite',
  [PUBLIC_ROUTE.verify]: 'token',
  [PUBLIC_ROUTE.resetPassword]: 'token',
};

/** Each such route's paths (aliases included), for reading the address before the router exists. */
const LINK_PATHS: ReadonlyMap<string, string> = new Map(
  publicRoutes.flatMap((r) => {
    const name = typeof r.name === 'string' && LINK_SECRET_PARAM[r.name] ? r.name : null;
    if (!name) return [];
    const aliases = r.alias === undefined ? [] : Array.isArray(r.alias) ? r.alias : [r.alias];
    return [r.path, ...aliases].map((p) => [p, name] as const);
  }),
);

/** A link's secret as it came in (unchecked: a repeated parameter arrives as an array). */
export interface LinkSecret {
  readonly raw: unknown;
}

interface Held extends LinkSecret {
  readonly route: string;
  /** The navigation that landed on the link's screen happened; any later one supersedes it. */
  claimed: boolean;
}

interface Store {
  /** Counts the link screens landed on; Root keys the logged-out view on it. */
  readonly generation: Ref<number>;
  held: Held | null;
}

const stores = new WeakMap<Router, Store>();

function routeName(to: Pick<RouteLocationNormalized, 'name'>): string | null {
  return typeof to.name === 'string' ? to.name : null;
}

function decode(text: string): string {
  try {
    return decodeURIComponent(text.replace(/\+/g, ' '));
  } catch {
    return text;
  }
}

/**
 * Keeps mailed-link secrets out of the address bar and the browser history:
 *
 * - `captureFromAddress` (the browser, before the router and its history exist): a link opened
 *   from a mail loses its secret before anything else runs, so neither the history state the
 *   router writes on start, nor the session boot, nor a failed chunk load ever sees it.
 * - A navigation guard: a link pasted into an open tab (popstate) is replaced by the same route
 *   without the secret; an in-app push to one is redirected before it reaches the history.
 *
 * The secret then waits in memory, bound to the navigation that lands on its screen: the screen's
 * view takes it once (useLinkSecret), and any later navigation (another page, a newer link, the
 * same screen without a secret) drops it. Each landing on a link screen counts as a new
 * `generation`, which remounts the logged-out view, so a new link never reuses an old screen.
 */
export interface LinkSecrets {
  captureFromAddress(win: Pick<Window, 'location' | 'history'>): void;
  install(router: Router): void;
}

export function createLinkSecrets(): LinkSecrets {
  const store: Store = { generation: ref(0), held: null };
  const hold = (route: string, raw: unknown) => {
    store.held = { route, raw, claimed: false };
  };
  return {
    captureFromAddress(win) {
      const { location, history } = win;
      if (!location.hash.startsWith('#/')) return;
      let body = location.hash.slice(1);
      const fragAt = body.indexOf('#');
      const frag = fragAt < 0 ? '' : body.slice(fragAt);
      if (fragAt >= 0) body = body.slice(0, fragAt);
      const queryAt = body.indexOf('?');
      if (queryAt < 0) return;
      const path = body.slice(0, queryAt);
      const route = LINK_PATHS.get(path);
      const param = route ? LINK_SECRET_PARAM[route] : undefined;
      if (!route || !param) return;
      const kept: string[] = [];
      const values: (string | null)[] = [];
      for (const part of body.slice(queryAt + 1).split('&')) {
        const eq = part.indexOf('=');
        if (part && decode(eq < 0 ? part : part.slice(0, eq)) === param) values.push(eq < 0 ? null : decode(part.slice(eq + 1)));
        else if (part) kept.push(part);
      }
      if (values.length === 0) return;
      hold(route, values.length === 1 ? values[0] : values);
      const hash = `#${path}${kept.length ? `?${kept.join('&')}` : ''}${frag}`;
      history.replaceState(history.state, '', `${location.pathname}${location.search}${hash}`);
    },
    install(router) {
      stores.set(router, store);
      router.beforeEach((to) => {
        const name = routeName(to);
        const param = name ? LINK_SECRET_PARAM[name] : undefined;
        if (!name || !param || to.query[param] === undefined) return true;
        hold(name, to.query[param]);
        const query = { ...to.query };
        delete query[param];
        // The address already shows the secret (initial load, a pasted link): replace that entry;
        // vue-router forces that redirect. An in-app push is redirected before any history write.
        const shown = router.resolve(router.options.history.location).fullPath === to.fullPath;
        return { path: to.path, query, hash: to.hash, ...(shown ? { replace: true } : {}) };
      });
      router.afterEach((to, from, failure) => {
        // A newer link pushed onto the very page already shown lands as a "duplicated" failure:
        // nothing navigated (nor reached the history), but its screen still starts afresh.
        if (failure && !isNavigationFailure(failure, NavigationFailureType.duplicated)) return;
        const name = routeName(to);
        let landed = false;
        if (store.held) {
          if (!store.held.claimed && store.held.route === name) landed = store.held.claimed = true;
          else if (!failure) store.held = null;
        }
        if (failure && !landed) return;
        if (landed || (name !== null && LINK_SECRET_PARAM[name] !== undefined && to.fullPath !== from.fullPath)) store.generation.value++;
      });
    },
  };
}

/**
 * The secret the link to `route` carried, handed out once (the caller owns it from now on), or
 * null when the current landing on `route` carried none.
 */
export function takeLinkSecret(router: Router, route: string): LinkSecret | null {
  const store = stores.get(router);
  const held = store?.held;
  if (!store || !held || !held.claimed || held.route !== route) return null;
  store.held = null;
  return { raw: held.raw };
}

/** How many link screens `router` landed on (0 for a router without link secrets). */
export function linkSecretGeneration(router: Router): Ref<number> {
  return stores.get(router)?.generation ?? ref(0);
}
