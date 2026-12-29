<script setup lang="ts">
import { computed } from 'vue';
import { useApiContext, useSession } from '../../composables/useApi';
import { useCurrentProject } from '../../composables/useCurrentProject';
import { currentMember } from '../../domain/project';
import { initials } from '../../domain/format';
import { emailInitials } from '../../domain/account';
import { useAccount } from '../../queries';
import type { ViewId, ViewInfo } from '../../router/views';
import { useNavCounts } from '../../composables/useNavCounts';
import { useAppState } from '../../state/appState';
import BrandMark from '../BrandMark.vue';
import Icon from '../Icon.vue';
import LegalLinks from '../LegalLinks.vue';
import ProjectAvatar from '../ProjectAvatar.vue';
import ScopeBadge from '../ScopeBadge.vue';
import InvitationCount from './InvitationCount.vue';

defineProps<{
  view: ViewId | null;
  /** The views this server serves (visibleViews), in nav order. */
  views: readonly ViewInfo[];
  /** On the Account page. */
  account: boolean;
  /** The user has no project at all: no views to show. */
  noProjects: boolean;
}>();
const emit = defineEmits<{ menu: [anchor: HTMLElement]; navigate: [view: ViewId]; account: [] }>();

const { state, actions } = useAppState();
const { project, open } = useCurrentProject();
const counts = useNavCounts();
const { demo, capabilities } = useApiContext();
const isDemo = computed(() => !!demo);
// Cloud: the user row is the Account entry (sign out lives on that page). Relay / demo: no
// accounts, so the row shows this project's member and signs out directly.
const accountQuery = useAccount();
const email = computed(() => accountQuery.value.data?.user.email ?? null);
const session = useSession();
// A failure is shown by App.vue (session.state.logoutError).
const signOut = () => session?.logout().catch(() => {});
const me = computed(() => (project.value ? currentMember(project.value) : null));
</script>

<template>
  <aside class="side" aria-label="Primary">
    <div class="brand" title="ZeroAggro — the dot in the zero shows this project's worst open severity">
      <BrandMark /><span class="word lbl"><span>Zero</span>Aggro</span>
    </div>
    <button
      v-if="project"
      type="button"
      class="proj-btn"
      aria-haspopup="menu"
      :aria-expanded="state.menu.open"
      title="Switch project"
      @click.stop="emit('menu', $event.currentTarget as HTMLElement)"
    >
      <ProjectAvatar :project="project" />
      <span class="proj-txt lbl"><span class="proj-name">{{ project.name }}</span><ScopeBadge :project="project" /></span>
      <Icon name="updown" class="lbl dim" />
      <InvitationCount v-if="capabilities.account" />
    </button>
    <button
      v-else-if="noProjects && capabilities.account"
      type="button"
      class="proj-btn blank"
      aria-haspopup="dialog"
      title="New project"
      aria-label="New project"
      data-testid="side-new-project"
      @click="actions.openCreateProject()"
    >
      <span class="proj-av"><Icon name="plus" /></span>
      <span class="proj-txt lbl"><span class="proj-name">New project</span><span class="proj-sub">No project yet</span></span>
      <InvitationCount />
    </button>
    <nav v-if="!noProjects" class="nav" aria-label="Views">
      <button
        v-for="(v, i) in views"
        :key="v.id"
        type="button"
        class="nav-i"
        :class="{ on: view === v.id }"
        :title="v.label"
        :data-n="v.id === 'dashboard' && open.length ? '' : undefined"
        :aria-current="view === v.id ? 'page' : undefined"
        @click="emit('navigate', v.id)"
      >
        <Icon :name="v.icon" /><span class="lbl-t">{{ v.label }}</span>
        <span v-if="counts[v.id]" class="count" :class="{ plain: counts[v.id]!.plain }" :data-testid="`count-${v.id}`" :title="counts[v.id]!.label">{{ counts[v.id]!.n }}</span>
        <kbd>{{ i + 1 }}</kbd>
      </button>
    </nav>
    <div class="side-foot">
      <div v-if="isDemo" class="demo-note">
        <b>Demo data</b><br />Switch project above · click the connection pill to cycle Cloud → Offline → LAN · toggle “Simulate All Clear” on the Dashboard.
      </div>
      <div v-if="capabilities.account" class="me">
        <button
          type="button"
          class="me-link"
          :class="{ on: account }"
          title="Account"
          aria-label="Account"
          data-testid="account-entry"
          :aria-current="account ? 'page' : undefined"
          @click="emit('account')"
        >
          <span class="avatar">{{ email ? emailInitials(email) : '?' }}</span>
          <span class="me-txt lbl"><b>{{ email ?? 'Account' }}</b><span>Account · sign out</span></span>
          <Icon name="user" class="lbl dim" />
        </button>
        <button type="button" class="icon-btn" title="Toggle light / dark" aria-label="Toggle light or dark theme" @click="actions.toggleTheme()">
          <Icon :name="state.theme === 'dark' ? 'sun' : 'moon'" />
        </button>
      </div>
      <div v-else class="me">
        <span v-if="me" class="avatar">{{ initials(me.name) }}</span>
        <span v-if="me" class="me-txt lbl"><b>{{ me.name }}</b><span>{{ me.role }} of this project</span></span>
        <button type="button" class="icon-btn" title="Toggle light / dark" aria-label="Toggle light or dark theme" @click="actions.toggleTheme()">
          <Icon :name="state.theme === 'dark' ? 'sun' : 'moon'" />
        </button>
        <button v-if="session" type="button" class="icon-btn" title="Sign out" aria-label="Sign out" data-testid="sign-out" @click="signOut">
          <Icon name="logout" />
        </button>
      </div>
      <!-- Cloud only (§ 5 DDG). Too narrow for the icon rail below 1100px: App.vue shows them under the view there. -->
      <LegalLinks v-if="capabilities.account" class="side-legal" />
    </div>
  </aside>
</template>
