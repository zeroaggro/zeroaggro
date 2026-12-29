/**
 * App-wide UI state: one module-scoped reactive singleton (no Pinia).
 * The route owns project + view; this owns everything else that survives view switches.
 */
import { reactive, readonly } from 'vue';
import { EMPTY_FILTER, type IssueFilter, type RouteFilter } from '../domain/issues';
import type { PresetId } from '../domain/zoomChart';
import type { SourceType } from '../api/types';

export type Theme = 'dark' | 'light';
export type ChartMode = 'chart' | 'table';

export interface MenuState {
  open: boolean;
  left: number;
  top: number;
}

/** A short confirmation: `name` is emphasized between the two parts. */
export interface Toast {
  before: string;
  name: string;
  after: string;
}

export interface AppState {
  projectId: string | null;
  theme: Theme;
  filter: IssueFilter;
  /** Expanded issue row id, if any. */
  expandedIssue: string | null;
  /** null = automatic (open when All Clear, collapsed otherwise). */
  historyOpen: boolean | null;
  /** Selected node per project. */
  selectedNode: Record<string, string>;
  /** The range chosen for the device's metrics; null = the device's default range. */
  range: PresetId | null;
  chartMode: ChartMode;
  menu: MenuState;
  /** The New project dialog (cloud); App.vue renders it. */
  createProjectOpen: boolean;
  /** Shown by App.vue for a few seconds; it survives the navigation after a change. */
  toast: Toast | null;
}

export const THEME_STORAGE_KEY = 'zeroaggro.theme';

function readStoredTheme(): Theme {
  try {
    const v = globalThis.localStorage?.getItem(THEME_STORAGE_KEY);
    return v === 'light' ? 'light' : 'dark';
  } catch {
    return 'dark';
  }
}

function writeStoredTheme(theme: Theme): void {
  try {
    globalThis.localStorage?.setItem(THEME_STORAGE_KEY, theme);
  } catch {
    /* storage blocked (private mode, sandbox): theme still applies for this session */
  }
}

function initial(): AppState {
  return {
    projectId: null,
    theme: readStoredTheme(),
    filter: { ...EMPTY_FILTER },
    expandedIssue: null,
    historyOpen: null,
    selectedNode: {},
    range: null,
    chartMode: 'chart',
    menu: { open: false, left: 0, top: 0 },
    createProjectOpen: false,
    toast: null,
  };
}

const state = reactive<AppState>(initial());

/** Clears per-project view state (filters, expansions, range). */
function resetProjectScopedState(): void {
  state.filter = { ...EMPTY_FILTER };
  state.expandedIssue = null;
  state.historyOpen = null;
  state.range = null;
}

const actions = {
  /** Switching project resets filters and per-project view state. */
  setProject(id: string | null): void {
    if (state.projectId === id) return;
    state.projectId = id;
    resetProjectScopedState();
    state.menu.open = false;
  },
  setRouteFilter(route: RouteFilter): void {
    state.filter = { route, source: null };
  },
  toggleSourceFilter(source: SourceType): void {
    state.filter = { ...state.filter, source: state.filter.source === source ? null : source };
  },
  clearFilter(): void {
    state.filter = { ...EMPTY_FILTER };
  },
  toggleIssue(id: string): void {
    state.expandedIssue = state.expandedIssue === id ? null : id;
  },
  setHistoryOpen(open: boolean | null): void {
    state.historyOpen = open;
  },
  /** Called after demo data flips (All Clear): collapse rows, history back to automatic. */
  resetIssueExpansion(): void {
    state.expandedIssue = null;
    state.historyOpen = null;
  },
  selectNode(projectId: string, nodeId: string): void {
    state.selectedNode = { ...state.selectedNode, [projectId]: nodeId };
    state.range = null;
  },
  setRange(range: PresetId | null): void {
    state.range = range;
  },
  setChartMode(mode: ChartMode): void {
    state.chartMode = mode;
  },
  toggleTheme(): void {
    state.theme = state.theme === 'dark' ? 'light' : 'dark';
    writeStoredTheme(state.theme);
  },
  openMenu(left: number, top: number): void {
    state.menu = { open: true, left, top };
  },
  closeMenu(): void {
    state.menu.open = false;
  },
  openCreateProject(): void {
    state.menu.open = false;
    state.createProjectOpen = true;
  },
  closeCreateProject(): void {
    state.createProjectOpen = false;
  },
  showToast(toast: Toast | null): void {
    state.toast = toast;
  },
};

export type AppActions = typeof actions;

export function useAppState(): { state: Readonly<AppState>; actions: AppActions } {
  return { state: readonly(state) as Readonly<AppState>, actions };
}

/** Test helper: restore the singleton to its initial state. */
export function resetAppState(): void {
  Object.assign(state, initial());
}
