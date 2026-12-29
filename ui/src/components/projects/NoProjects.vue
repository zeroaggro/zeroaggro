<script setup lang="ts">
/**
 * An account without projects (approved mockup docs/mockups/zeroaggro-projects.html, P3): create
 * one, or answer a waiting invitation. Without accounts (relay, demo) nothing can be created here.
 */
import { computed } from 'vue';
import { useApiContext } from '../../composables/useApi';
import { ownedQuota } from '../../domain/projects';
import { useAccount } from '../../queries';
import { useAppState } from '../../state/appState';
import Icon from '../Icon.vue';
import InvitationStrip from '../overview/InvitationStrip.vue';

const { capabilities } = useApiContext();
const { actions } = useAppState();
const account = useAccount();
const quota = computed(() => ownedQuota(account.value.data));
</script>

<template>
  <div class="no-proj" data-testid="no-projects">
    <InvitationStrip v-if="capabilities.account" />
    <section class="empty">
      <div class="empty-ic"><Icon name="grid" /></div>
      <h2>No projects yet</h2>
      <template v-if="capabilities.account">
        <p>
          A project holds your nodes, sources, sinks, analytics apps and team, separate from every other project. Create one to start, or ask a teammate to
          invite you to theirs.
        </p>
        <button type="button" class="btn primary" aria-haspopup="dialog" data-testid="no-projects-create" @click="actions.openCreateProject()">
          <Icon name="plus" />Create project
        </button>
        <p v-if="quota" class="hint" data-testid="no-projects-quota">
          {{ quota.owned }} of {{ quota.max }} owned {{ quota.max === 1 ? 'project' : 'projects' }} used<template v-if="quota.plan"> on {{ quota.plan }}</template>
        </p>
      </template>
      <p v-else>This server has no project to show.</p>
    </section>
  </div>
</template>
