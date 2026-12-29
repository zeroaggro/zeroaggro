<script setup lang="ts">
import { computed } from 'vue';
import { useApiContext } from '../../composables/useApi';
import { useConnection } from '../../composables/useConnection';
import { emailInitials } from '../../domain/account';
import { useAccount } from '../../queries';
import { useCurrentProject } from '../../composables/useCurrentProject';
import { initials } from '../../domain/format';
import { isShared } from '../../domain/project';
import { viewInfo, type ViewId } from '../../router/views';
import { useAppState } from '../../state/appState';
import BrandMark from '../BrandMark.vue';
import Icon from '../Icon.vue';
import ProjectAvatar from '../ProjectAvatar.vue';
import ScopeBadge from '../ScopeBadge.vue';
import InvitationCount from './InvitationCount.vue';

const props = defineProps<{ view: ViewId | null; /** On the Account page. */ account: boolean; /** The user has no project at all. */ noProjects: boolean }>();
const emit = defineEmits<{ menu: [anchor: HTMLElement]; account: [] }>();

const { state, actions } = useAppState();
const { project } = useCurrentProject();
const conn = useConnection();
const { capabilities } = useApiContext();
const accountQuery = useAccount();
const email = computed(() => accountQuery.value.data?.user.email ?? null);
const d = conn.display;
const title = computed(() => (props.view ? viewInfo(props.view).title : ''));

function onPill() {
  if (conn.isDemo.value) conn.cycleDemo();
  else if (d.value.mode === 'cloud_offline') conn.switchToRelay();
}
</script>

<template>
  <header class="topbar">
    <span class="tb-mark"><BrandMark /></span>
    <div v-if="account" class="crumb"><b class="cv-account">Account</b></div>
    <div v-else-if="noProjects" class="crumb" data-testid="crumb-no-project"><b>No project</b></div>
    <div v-else class="crumb">
      <button
        v-if="project"
        type="button"
        class="tb-proj"
        aria-haspopup="menu"
        :aria-expanded="state.menu.open"
        title="Switch project"
        @click.stop="emit('menu', $event.currentTarget as HTMLElement)"
      >
        <ProjectAvatar :project="project" small /><b>{{ project.name }}</b><Icon name="down" size="sm" class="chev" />
        <InvitationCount v-if="capabilities.account" />
      </button>
      <ScopeBadge v-if="project" :project="project" />
      <span v-if="project?.members && isShared(project)" class="members">
        <span v-for="(m, i) in project.members" :key="m.user_id" class="avatar" :class="{ b: i > 0 }" :title="`${m.name} · ${m.role}`">{{ initials(m.name) }}</span>
      </span>
      <span class="sep">/</span><b class="cv">{{ title }}</b>
    </div>
    <span class="spacer" />
    <button
      type="button"
      class="pill"
      :class="d.cls"
      data-testid="connection-pill"
      :title="conn.isDemo.value ? 'Demo: click to cycle Cloud → Cloud Offline → Local Relay' : `${d.long} · ${d.sub}`"
      :aria-label="`Connection: ${d.long} (${d.sub})`"
      @click="onPill"
    >
      <span class="dot" /><Icon :name="d.icon" /><span class="pill-long">{{ d.long }}</span><span class="pill-short">{{ d.short }}</span><span class="pill-sub" :class="{ mono: d.mode === 'relay' }">{{ d.sub }}</span>
    </button>
    <button type="button" class="icon-btn" title="Toggle light / dark" aria-label="Toggle light or dark theme" @click="actions.toggleTheme()">
      <Icon :name="state.theme === 'dark' ? 'sun' : 'moon'" />
    </button>
    <!-- Phones have no sidebar: the avatar is the Account entry there. -->
    <button
      v-if="capabilities.account"
      type="button"
      class="avatar tb-me"
      :class="{ on: account }"
      title="Account"
      aria-label="Account"
      :aria-current="account ? 'page' : undefined"
      data-testid="account-entry-mobile"
      @click="emit('account')"
    >
      {{ email ? emailInitials(email) : '?' }}
    </button>
  </header>
</template>
