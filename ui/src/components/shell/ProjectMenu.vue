<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue';
import type { Project } from '../../api/types';
import { useApiContext, useSession } from '../../composables/useApi';
import { useAccount, useOpenIssuesByProject, useProjects } from '../../queries';
import { projectBlurb } from '../../domain/project';
import { ownedQuota } from '../../domain/projects';
import { useAppState } from '../../state/appState';
import Icon from '../Icon.vue';
import ProjectAvatar from '../ProjectAvatar.vue';
import ScopeBadge from '../ScopeBadge.vue';

const emit = defineEmits<{ select: [projectId: string] }>();
const { state, actions } = useAppState();
const session = useSession();
const { capabilities, demo } = useApiContext();
// Cloud: how many projects the account owns, of how many its plan allows.
const account = useAccount();
const quota = computed(() => ownedQuota(account.value.data));
// A failure is shown by App.vue (session.state.logoutError).
function signOut() {
  actions.closeMenu();
  session?.logout().catch(() => {});
}
const projects = useProjects();
const list = computed(() => projects.value.data ?? []);
// Per-project open counts cost one request per project, so load them on the first open only.
const everOpened = ref(state.menu.open);
watch(
  () => state.menu.open,
  (open) => {
    if (open) everOpened.value = true;
  },
);
const ids = computed(() => (everOpened.value ? list.value.map((p) => p.id) : []));
const openBy = useOpenIssuesByProject(ids);
const el = ref<HTMLElement | null>(null);

function openCount(id: string): number | null {
  return openBy.value.data?.[id]?.length ?? null;
}

/** Cloud: a project the user only joined; it doesn't count against their own plan. */
function joinedAs(p: Project): string {
  if (!capabilities.account || p.role === 'owner') return '';
  return p.role === 'editor' ? 'you’re an editor' : 'you’re a viewer';
}

/** "3 nodes · 9 sources · 4 open": the known parts only. */
function menuSub(p: Project): string {
  const n = openCount(p.id);
  return [projectBlurb(p), n === null ? '' : n ? `${n} open` : 'all clear', joinedAs(p)].filter(Boolean).join(' · ');
}

// Keep the menu inside the viewport once its width is known.
const pos = ref({ left: 0, top: 0 });
watch(
  () => [state.menu.open, state.menu.left, state.menu.top] as const,
  async ([open, left, top]) => {
    pos.value = { left, top };
    if (!open) return;
    await nextTick();
    const w = el.value?.offsetWidth ?? 318;
    const vw = document.documentElement.clientWidth || window.innerWidth;
    pos.value = { left: Math.max(12, Math.min(left, vw - w - 12)), top };
    el.value?.querySelector<HTMLElement>('[aria-checked="true"]')?.focus();
  },
  { immediate: true },
);
</script>

<template>
  <div
    v-show="state.menu.open"
    ref="el"
    class="menu"
    role="menu"
    aria-label="Projects"
    :style="{ left: `${pos.left}px`, top: `${pos.top}px` }"
    @click.stop
  >
    <div class="menu-h">Projects</div>
    <button
      v-for="p in list"
      :key="p.id"
      type="button"
      class="menu-i"
      role="menuitemradio"
      :aria-checked="p.id === state.projectId"
      @click="emit('select', p.id)"
    >
      <ProjectAvatar :project="p" />
      <span class="proj-txt">
        <span class="proj-name">{{ p.name }}</span>
        <span class="flex flex-wrap items-center gap-2">
          <ScopeBadge :project="p" />
          <span class="menu-sub">{{ menuSub(p) }}</span>
        </span>
      </span>
      <Icon v-if="p.id === state.projectId" name="check" class="check" />
    </button>
    <!-- Also at the limit: the dialog explains it. The relay's one project comes from its config. -->
    <button v-if="capabilities.account" type="button" class="menu-i" role="menuitem" aria-haspopup="dialog" data-testid="menu-new-project" @click="actions.openCreateProject()">
      <span class="proj-av"><Icon name="plus" /></span><span class="proj-txt"><span class="proj-name font-medium">New project</span></span>
      <span
        v-if="quota"
        class="menu-q"
        :class="{ full: quota.full }"
        :title="`Projects you own, of the ${quota.max} your ${quota.plan ? `${quota.plan} ` : ''}plan allows`"
        data-testid="menu-quota"
      >{{ quota.owned }} / {{ quota.max }} owned</span>
    </button>
    <button v-else-if="demo" type="button" class="menu-i" role="menuitem" disabled title="The demo’s projects are fixed" data-testid="menu-new-project">
      <span class="proj-av"><Icon name="plus" /></span><span class="proj-txt"><span class="proj-name font-medium">New project</span></span>
    </button>
    <button type="button" class="menu-i" role="menuitem" @click="actions.toggleTheme()">
      <span class="proj-av"><Icon :name="state.theme === 'dark' ? 'sun' : 'moon'" /></span>
      <span class="proj-txt"><span class="proj-name font-medium">Switch to {{ state.theme === 'dark' ? 'light' : 'dark' }} theme</span></span>
    </button>
    <button v-if="session" type="button" class="menu-i" role="menuitem" data-testid="menu-sign-out" @click="signOut">
      <span class="proj-av"><Icon name="logout" /></span><span class="proj-txt"><span class="proj-name font-medium">Sign out</span></span>
    </button>
    <div class="menu-f">Every agent, source, sink, analytics app and ingest token belongs to exactly one project. Members of a shared project never see your private ones.</div>
  </div>
</template>
