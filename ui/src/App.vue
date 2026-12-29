<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, watch, watchEffect } from 'vue';
import { useRoute, useRouter, type RouteLocationRaw } from 'vue-router';
import AppSidebar from './components/shell/AppSidebar.vue';
import AppTopbar from './components/shell/AppTopbar.vue';
import ConnectionBanner from './components/shell/ConnectionBanner.vue';
import MobileTabs from './components/shell/MobileTabs.vue';
import ProjectMenu from './components/shell/ProjectMenu.vue';
import { useCurrentProject } from './composables/useCurrentProject';
import { useApiContext, useSession } from './composables/useApi';
import { useGlobalShortcuts } from './composables/shortcuts';
import { provideNow, useAutoRefresh } from './composables/live';
import { useProjects } from './queries';
import { isShared } from './domain/project';
import { stateKey } from './domain/severity';
import { ACCOUNT_ROUTE, APP_ROUTE, DEVICE_ROUTE, isViewAvailable, visibleViews, type ViewId } from './router/views';
import { useAppState } from './state/appState';
import CreateProjectDialog from './components/projects/CreateProjectDialog.vue';
import NoProjects from './components/projects/NoProjects.vue';
import Icon from './components/Icon.vue';
import LegalLinks from './components/LegalLinks.vue';
import QueryError from './components/QueryError.vue';
import { describeApiError } from './api/errors';
import { currentRefreshError as refreshError } from './queries/cache';

const route = useRoute();
const router = useRouter();
const { state, actions } = useAppState();
const projects = useProjects();
const { project, open, health } = useCurrentProject();
const session = useSession();
const { capabilities } = useApiContext();

// Live data: one reactive clock for relative times, and periodic refetching (http mode only).
provideNow();
useAutoRefresh();

// A detail page (one device, one app) belongs to its list's view.
const view = computed<ViewId | null>(() => route.meta.view ?? null);
const routeProject = computed(() => (typeof route.params.projectId === 'string' ? route.params.projectId : null));
const onAccount = computed(() => route.name === ACCOUNT_ROUTE);
/** False only until the address the page was opened with has loaded its view: every address matches a route. */
const routeReady = computed(() => route.matched.length > 0);
const noProjects = computed(() => projects.value.data?.length === 0);

// The Account page exists only where accounts do (cloud); elsewhere its route goes to `/`.
watchEffect(() => {
  if (onAccount.value && !capabilities.account) void router.replace('/');
});

// A view the server doesn't serve (Apps on the relay) never mounts: its route goes to the
// dashboard of the same project before any of its queries could run.
const viewAvailable = computed(() => !view.value || isViewAvailable(view.value, capabilities));
watchEffect(() => {
  if (!viewAvailable.value && routeProject.value) void router.replace({ name: 'dashboard', params: { projectId: routeProject.value } });
});
const views = computed(() => visibleViews(capabilities));

/** The project-less address of a view or a detail page, in project `projectId`. */
function inProject(projectId: string): RouteLocationRaw {
  const { deviceId, appId } = route.params;
  // Only a view's own query (`?setup`): a mailed link's parameters end here.
  const query = view.value ? route.query : {};
  if (typeof deviceId === 'string') return { name: DEVICE_ROUTE, params: { projectId, deviceId }, query };
  if (typeof appId === 'string') return { name: APP_ROUTE, params: { projectId, appId }, query };
  return { name: view.value ?? 'dashboard', params: { projectId }, query };
}

// Route → state. An unknown project id falls back to the first project, a missing one to the
// current project (or the first). The Account page has no project in its route: it keeps the last
// project (or the first) for the switcher. Projects may load before the first view's code: a redirect
// then would replace the address the page was opened with.
watch(
  [routeProject, () => projects.value.data, onAccount, routeReady, () => route.fullPath] as const,
  ([id, list, account, ready]) => {
    if (!list || !ready) return;
    if (!list.length) {
      // None left, or none yet: no view has anything to show.
      actions.setProject(null);
      if (!account && id !== null) void router.replace('/');
      return;
    }
    if (account) {
      if (!list.some((p) => p.id === state.projectId) && list[0]) actions.setProject(list[0].id);
      return;
    }
    const known = id && list.some((p) => p.id === id);
    if (known) {
      actions.setProject(id);
    } else if (id === null) {
      void router.replace(inProject((list.find((p) => p.id === state.projectId) ?? list[0]!).id));
    } else {
      // Another project's device or app is not in the fallback project: its list opens instead.
      void router.replace({ name: view.value ?? 'dashboard', params: { projectId: list[0]!.id } });
    }
  },
  { immediate: true },
);

watchEffect(() => {
  document.documentElement.dataset.theme = state.theme;
});
watchEffect(() => {
  const name = project.value?.name;
  if (onAccount.value) document.title = 'Account — ZeroAggro';
  else document.title = name ? `${open.value.length ? `(${open.value.length}) ` : ''}${name} — ZeroAggro` : 'ZeroAggro';
});

function navigate(v: ViewId) {
  actions.closeMenu();
  if (!state.projectId) return;
  void router.push({ name: v, params: { projectId: state.projectId } });
}

function openAccount() {
  actions.closeMenu();
  void router.push({ name: ACCOUNT_ROUTE });
}

function selectProject(id: string) {
  actions.closeMenu();
  void router.push({ name: view.value ?? 'dashboard', params: { projectId: id } });
}

/** The switcher button that opened the menu last: focus goes back there after a dialog from the menu. */
let menuAnchor: HTMLElement | null = null;
function toggleMenu(anchor: HTMLElement) {
  if (state.menu.open) return actions.closeMenu();
  menuAnchor = anchor;
  const r = anchor.getBoundingClientRect();
  const sideways = r.width < 60 && r.left < 60;
  actions.openMenu(sideways ? r.right + 10 : r.left, sideways ? r.top : r.bottom + 6);
}

/* ── New project dialog and the confirmation toast (cloud) ── */
let createTrigger: HTMLElement | null = null;
watch(
  () => state.createProjectOpen,
  async (isOpen) => {
    if (isOpen) {
      const from = document.activeElement;
      createTrigger = from instanceof HTMLElement && !from.closest('.menu') ? from : menuAnchor;
      return;
    }
    await nextTick();
    if (createTrigger?.isConnected) createTrigger.focus();
    createTrigger = null;
  },
);

/** How long the confirmation stays up. */
const TOAST_MS = 5000;
let toastTimer: ReturnType<typeof setTimeout> | undefined;
watch(
  () => state.toast,
  (t) => {
    clearTimeout(toastTimer);
    if (t) toastTimer = setTimeout(() => actions.showToast(null), TOAST_MS);
  },
);
// Signing out unmounts the dashboard: the next session starts without either.
onBeforeUnmount(() => {
  clearTimeout(toastTimer);
  actions.closeCreateProject();
  actions.showToast(null);
});

useGlobalShortcuts(
  (action) => {
    if (action.kind === 'escape') return actions.closeMenu();
    navigate(action.view);
  },
  () => views.value,
);

// Close the menu on outside clicks and on width changes (height-only resizes are the mobile URL bar).
let lastWidth = 0;
const onDocClick = () => actions.closeMenu();
const onResize = () => {
  if (window.innerWidth === lastWidth) return;
  lastWidth = window.innerWidth;
  actions.closeMenu();
};
onMounted(() => {
  lastWidth = window.innerWidth;
  document.addEventListener('click', onDocClick);
  window.addEventListener('resize', onResize);
});
onBeforeUnmount(() => {
  document.removeEventListener('click', onDocClick);
  window.removeEventListener('resize', onResize);
});
</script>

<template>
  <div class="app" :data-state="stateKey(health)" :data-scope="project && isShared(project) ? 'shared' : 'private'">
    <AppSidebar :view="view" :views="views" :account="onAccount" :no-projects="noProjects" @menu="toggleMenu" @navigate="navigate" @account="openAccount" />
    <div class="main">
      <AppTopbar :view="view" :account="onAccount" :no-projects="noProjects" @menu="toggleMenu" @account="openAccount" />
      <ConnectionBanner />
      <main class="view">
        <p v-if="session?.state.logoutError" class="dim" role="alert" data-testid="logout-error">
          Couldn’t sign out ({{ describeApiError(session.state.logoutError) }}). You are still signed in.
          <button type="button" class="btn ghost" data-testid="logout-error-dismiss" @click="session.dismissLogoutError()">Dismiss</button>
        </p>
        <p v-if="refreshError" class="dim" role="status" data-testid="refresh-error">Couldn’t refresh ({{ describeApiError(refreshError) }}). Showing the last loaded data.</p>
        <RouterView v-if="onAccount && capabilities.account" />
        <QueryError v-else-if="projects.error" title="Couldn’t load projects" :error="projects.error" />
        <RouterView v-else-if="project && viewAvailable" :key="project.id" />
        <NoProjects v-else-if="noProjects" />
        <p v-else class="dim" role="status" data-testid="loading">Loading…</p>
        <!-- Cloud only (§ 5 DDG): below 1100px, where the sidebar is an icon rail or hidden. -->
        <LegalLinks v-if="capabilities.account" class="view-legal" />
      </main>
    </div>
    <MobileTabs v-if="!noProjects" :view="view" :views="views" @navigate="navigate" />
    <ProjectMenu @select="selectProject" />
    <CreateProjectDialog v-if="state.createProjectOpen && capabilities.account" @close="actions.closeCreateProject()" />
    <div v-if="state.toast" class="toast" role="status" data-testid="toast">
      <Icon name="check" size="sm" /><span>{{ state.toast.before }}<b>{{ state.toast.name }}</b>{{ state.toast.after }}</span>
      <button type="button" class="icon-btn" aria-label="Dismiss" title="Dismiss" data-testid="toast-dismiss" @click="actions.showToast(null)"><Icon name="x" size="sm" /></button>
    </div>
  </div>
</template>
