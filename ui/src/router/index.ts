import { createRouter, createWebHashHistory, type RouterHistory, type RouteRecordRaw } from 'vue-router';
import { ACCOUNT_ROUTE, APP_ROUTE, DEVICE_ROUTE, VIEWS, type ViewId } from './views';
import { createLinkSecrets } from './linkSecrets';
import { publicRoutes } from './publicRoutes';

const components = {
  dashboard: () => import('../views/DashboardView.vue'),
  devices: () => import('../views/DevicesView.vue'),
  apps: () => import('../views/AppsView.vue'),
  sinks: () => import('../views/SinksView.vue'),
  team: () => import('../views/TeamView.vue'),
} satisfies Record<ViewId, unknown>;

/** Views from before #278: their addresses keep working (bookmarks, links in sent messages). */
const LEGACY_VIEWS: Record<string, ViewId> = { overview: 'dashboard', nodes: 'devices', sources: 'devices', analytics: 'apps' };

const nothing = { render: () => null };
/** `:id` of a project-less detail address; `#/devices/sinks` stays view "sinks" of a project "devices". */
const detailId = `((?!(?:${[...VIEWS.map((v) => v.id), ...Object.keys(LEGACY_VIEWS)].join('|')}\\)/?$\\)[^/]+)`;

/**
 * Hash routes `#/<project>/<view>` so the embedded Go file servers never 404 on deep links.
 * `/` renders nothing; App.vue redirects it to the first project once projects load. So do the
 * project-less addresses `#/<view>` (`#/devices`, `#/apps/<app>`, …) and their old names: App.vue
 * opens them in the current project.
 * `/account` is the person's page (cloud only, ApiCapabilities.account), not a project view; it
 * comes before `/:projectId` so "account" is never read as a project id. A relay project whose
 * configured id is literally `account`, or the name of a view, is reached through
 * `#/account/<view>` instead.
 */
export const routes: RouteRecordRaw[] = [
  ...publicRoutes,
  { path: '/', name: 'root', component: nothing },
  { path: '/account', name: ACCOUNT_ROUTE, component: () => import('../views/AccountView.vue') },
  ...VIEWS.map<RouteRecordRaw>((v) => ({ path: `/${v.id}`, component: nothing, meta: { view: v.id } })),
  { path: `/devices/:deviceId${detailId}`, component: nothing, meta: { view: 'devices' } },
  { path: `/apps/:appId${detailId}`, component: nothing, meta: { view: 'apps' } },
  ...Object.entries(LEGACY_VIEWS).map<RouteRecordRaw>(([old, view]) => ({ path: `/${old}`, redirect: `/${view}` })),
  { path: '/:projectId', redirect: (to) => ({ name: 'dashboard', params: { projectId: to.params.projectId } }) },
  ...VIEWS.map<RouteRecordRaw>((v) => ({
    path: `/:projectId/${v.id}`,
    name: v.id,
    component: components[v.id],
    meta: { view: v.id },
  })),
  { path: '/:projectId/devices/:deviceId', name: DEVICE_ROUTE, component: () => import('../views/DeviceView.vue'), props: (to) => ({ deviceId: to.params.deviceId }), meta: { view: 'devices' } },
  { path: '/:projectId/apps/:appId', name: APP_ROUTE, component: () => import('../views/AnalyticsView.vue'), props: (to) => ({ appId: to.params.appId }), meta: { view: 'apps' } },
  ...Object.entries(LEGACY_VIEWS).map<RouteRecordRaw>(([old, view]) => ({
    path: `/:projectId/${old}`,
    redirect: (to) => ({ name: view, params: { projectId: to.params.projectId } }),
  })),
  { path: '/:pathMatch(.*)*', redirect: '/' },
];

/**
 * The app's router, on the browser's hash history unless `history` is given (tests). A mailed
 * link's secret leaves the address before that history is created (linkSecrets.ts).
 */
export function createAppRouter(history?: RouterHistory) {
  const secrets = createLinkSecrets();
  if (!history) {
    secrets.captureFromAddress(window);
    history = createWebHashHistory();
  }
  const router = createRouter({
    history,
    routes,
    scrollBehavior: () => ({ top: 0 }),
  });
  secrets.install(router);
  return router;
}
