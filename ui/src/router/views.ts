import type { ApiCapabilities } from '../api/client';
import type { IconName } from '../components/icons';

export type ViewId = 'dashboard' | 'devices' | 'apps' | 'sinks' | 'team';

export interface ViewInfo {
  id: ViewId;
  /** Sidebar label. */
  label: string;
  /** Topbar breadcrumb title. */
  title: string;
  /** Mobile tab label. */
  short: string;
  icon: IconName;
  /**
   * The capability the view needs (ApiCapabilities). Without it the view has no nav entry, no
   * shortcut, and its route redirects to the dashboard: Apps (analytics) exist on the cloud only.
   */
  requires?: 'analytics';
}

/** Order of the nav; the visible views (visibleViews) take the 1–9 keyboard shortcuts in it. */
export const VIEWS: readonly ViewInfo[] = [
  { id: 'dashboard', label: 'Dashboard', title: 'Dashboard', short: 'Dashboard', icon: 'board' },
  { id: 'devices', label: 'Devices', title: 'Devices', short: 'Devices', icon: 'server' },
  { id: 'apps', label: 'Apps', title: 'Apps', short: 'Apps', icon: 'gamepad', requires: 'analytics' },
  { id: 'sinks', label: 'Sinks & Routing', title: 'Sinks & Routing', short: 'Sinks', icon: 'send' },
  { id: 'team', label: 'Team & Settings', title: 'Team & Settings', short: 'Team', icon: 'users' },
];

/** Route name of the Account page: not a project view, so not in VIEWS or the 1–5 shortcuts. */
export const ACCOUNT_ROUTE = 'account';

/** Route names of one device and one app: they belong to the views `devices` and `apps`. */
export const DEVICE_ROUTE = 'device';
export const APP_ROUTE = 'app';

declare module 'vue-router' {
  interface RouteMeta {
    /** The view a route belongs to: its nav entry, its capability and where a project switch leads. */
    view?: ViewId;
  }
}

/** `?setup` on the Apps route: open the form for a new app (the Dashboard's Add app). */
export const SETUP_QUERY = 'setup';

export function isViewId(v: unknown): v is ViewId {
  return VIEWS.some((x) => x.id === v);
}

export function viewInfo(id: ViewId): ViewInfo {
  return VIEWS.find((v) => v.id === id)!;
}

/** Whether the server behind `caps` serves view `id`. */
export function isViewAvailable(id: ViewId, caps: Pick<ApiCapabilities, 'analytics'>): boolean {
  const req = viewInfo(id).requires;
  return !req || caps[req];
}

/** The views this server serves, in nav order: the sidebar, the mobile tabs and the shortcuts. */
export function visibleViews(caps: Pick<ApiCapabilities, 'analytics'>): ViewInfo[] {
  return VIEWS.filter((v) => isViewAvailable(v.id, caps));
}
